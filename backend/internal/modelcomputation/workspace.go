package modelcomputation

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dynamic-pdb/backend/internal/mmtbx"
	"dynamic-pdb/backend/internal/modelfiles"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/lib/cif"
)

const (
	// UncheckedFileDelay: a file is not in our bucket and the checksum job has not read it yet.
	UncheckedFileDelay = time.Hour

	// modelFilenameStem names the model file in the run's working directory; its extension says
	// its format, and the run's command names it.
	modelFilenameStem = "model"
	readBufferSize    = 64 * 1024
)

// Workspace is one claimed model's working directory, with what a Computation needs around its
// script: the job's clock and the model's files.
type Workspace struct {
	// Dir is the run's working directory; the job removes it after the model.
	Dir string
	job *Job
}

// Now is the job's clock.
func (w *Workspace) Now() time.Time {
	return w.job.now()
}

// Eligible says why a claimed model gets no value as it is now, whatever the kind, or "" when it
// may get one: its entry and model are active and its active revision has a coordinate file.
func Eligible(claim models.ModelComputationClaim) (reason string, detail string) {
	switch {
	case !claim.EntryActive:
		return ReasonEntryNotActive, "the entry is not active"
	case !claim.ModelActive:
		return ReasonModelNotActive, "the model is not active"
	case claim.RevisionID == nil || claim.ModelFile == nil:
		return ReasonNoModelFile, "the model's active revision has no coordinate file"
	}
	return "", ""
}

// FetchModel downloads the model's coordinate file into Dir, unzipped, named by its format, and
// returns its name. A non-nil verdict says why the model is not scored now.
func (w *Workspace) FetchModel(ctx context.Context, file models.ComputationFile) (string, *Verdict) {
	key, stop := w.locate(file, ReasonModelFileNotStored)
	if stop != nil {
		return "", stop
	}
	var name string
	err := w.download(ctx, key, func(source io.Reader) (io.Reader, string, error) {
		body, format, err := modelfiles.OpenStructure(source, file.Format)
		if err != nil {
			return nil, "", err
		}
		name, err = structureFilename(format)
		return body, name, err
	})
	if err != nil {
		return "", fetchFailed(ctx, err, ReasonModelFileNotStructure)
	}
	return name, nil
}

// FetchFile downloads another input file into Dir as name, unzipped when it is gzipped. A non-nil
// verdict says why the model is not scored now: no value with notStoredReason when our bucket
// holds no copy, or with unreadableReason when the file can never be read.
func (w *Workspace) FetchFile(
	ctx context.Context,
	file models.ComputationFile,
	name string,
	notStoredReason string,
	unreadableReason string,
) *Verdict {
	key, stop := w.locate(file, notStoredReason)
	if stop != nil {
		return stop
	}
	err := w.download(ctx, key, func(source io.Reader) (io.Reader, string, error) {
		body, err := gunzipped(source)
		return body, name, err
	})
	if err != nil {
		return fetchFailed(ctx, err, unreadableReason)
	}
	return nil
}

// fetchFailed is the verdict on a failed download: stopped when the run ended, no value when the
// file can never be read (permanentReason), otherwise a retry.
func fetchFailed(ctx context.Context, err error, permanentReason string) *Verdict {
	var result Verdict
	switch {
	case ctx.Err() != nil:
		result = Stopped()
	case modelfiles.IsPermanent(err):
		result = NoValue(permanentReason, err.Error())
	default:
		result = Retry(ReasonDownload, err)
	}
	return &result
}

func structureFilename(format cif.StructureFormat) (string, error) {
	switch format {
	case cif.FormatMMCIF:
		return modelFilenameStem + ".cif", nil
	case cif.FormatPDB:
		return modelFilenameStem + ".pdb", nil
	default:
		return "", fmt.Errorf("unknown structure format %d", format)
	}
}

// locate returns the bucket key a file is read from. A non-nil verdict says why it cannot be read
// now: the checksum job has not read the external file yet (deferred), or our bucket holds no
// copy of it (no value, with notStoredReason).
func (w *Workspace) locate(file models.ComputationFile, notStoredReason string) (string, *Verdict) {
	if file.URI != nil {
		if key, stored := w.job.files.StoredKey(*file.URI); stored {
			return key, nil
		}
		if file.CopyStatus == nil {
			wait := Defer(UncheckedFileDelay, fmt.Sprintf("the checksum job has not read %s yet", file.Name))
			return "", &wait
		}
	}
	key, _, err := modelfiles.StoredKey(w.job.files, modelfiles.Location{
		URI:        file.URI,
		CopyStatus: file.CopyStatus,
		StoredURI:  file.StoredURI,
	})
	if err != nil {
		result := NoValue(notStoredReason, fmt.Sprintf("%s: %s", file.Name, err))
		if !modelfiles.IsPermanent(err) {
			result = Failed(notStoredReason, err)
		}
		return "", &result
	}
	return key, nil
}

// download writes the object at key into Dir, through open, which unzips it and names it.
func (w *Workspace) download(
	ctx context.Context,
	key string,
	open func(source io.Reader) (io.Reader, string, error),
) error {
	fileCtx, cancel := context.WithTimeout(ctx, w.job.cfg.FileTimeout)
	defer cancel()
	object, err := w.job.files.Open(fileCtx, key)
	if err != nil {
		return fmt.Errorf("open %s: %w", key, err)
	}
	defer func() {
		if closeErr := object.Close(); closeErr != nil {
			w.job.logger.Warn("close downloaded object failed", "key", key, "err", closeErr)
		}
	}()
	body, name, err := open(object)
	if err != nil {
		return fmt.Errorf("read %s: %w", key, err)
	}
	if name != filepath.Base(name) {
		return fmt.Errorf("input file name %q is not a plain file name", name)
	}
	target, err := os.Create(filepath.Join(w.Dir, name)) //nolint:gosec // name is a plain file name the computation chose
	if err != nil {
		return fmt.Errorf("create %s: %w", name, err)
	}
	_, copyErr := io.Copy(target, body)
	if err := errors.Join(copyErr, target.Close()); err != nil {
		return fmt.Errorf("download %s: %w", key, err)
	}
	return nil
}

// gunzipped returns the file's bytes, unzipped when they start with a gzip header.
func gunzipped(source io.Reader) (io.Reader, error) {
	buffered := bufio.NewReaderSize(source, readBufferSize)
	magic, err := buffered.Peek(2)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read the first bytes: %w", err)
	}
	if len(magic) < 2 || magic[0] != 0x1f || magic[1] != 0x8b {
		return buffered, nil
	}
	unzipped, err := gzip.NewReader(buffered)
	if err != nil {
		return nil, fmt.Errorf("read the gzip header: %w: %w", modelfiles.Permanent("the file starts like gzip but is not"), err)
	}
	return unzipped, nil
}

// ScriptFailure is the verdict on a script run that returned err: nil when err is nil and the run
// goes on. It returns an error when the run cannot go on: the image's cctbx changed under it, or
// the script could not start.
func ScriptFailure(ctx context.Context, err error) (*Verdict, error) {
	var result Verdict
	switch {
	case ctx.Err() != nil:
		result = Stopped()
	case err == nil:
		return nil, nil //nolint:nilnil // no verdict: the run succeeded
	case errors.Is(err, mmtbx.ErrTimeout):
		result = Failed(ReasonTimeout, err)
	case errors.Is(err, mmtbx.ErrMemoryLimit):
		result = Failed(ReasonMemoryLimit, err)
	case errors.Is(err, mmtbx.ErrVersion):
		return nil, fmt.Errorf("the image changed during the run: %w", err)
	case errors.Is(err, mmtbx.ErrScript):
		result = Failed(ReasonScriptError, err)
	default:
		return nil, fmt.Errorf("start the script: %w", err)
	}
	return &result, nil
}

// RunParameters are a run's parameters: the settings and counts the script recorded (parameters,
// encoded as JSON), and the script itself.
func RunParameters(parameters any, script mmtbx.Script) (map[string]any, error) {
	encoded, err := json.Marshal(parameters)
	if err != nil {
		return nil, fmt.Errorf("encode the run parameters: %w", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		return nil, fmt.Errorf("decode the run parameters: %w", err)
	}
	if decoded == nil {
		return nil, errors.New("the script recorded no parameters")
	}
	decoded["script"] = map[string]any{
		"name":    script.Name,
		"version": script.Version,
		"sha256":  script.SHA256,
	}
	return decoded, nil
}

// makeWorkDir makes the run's working directory under root (the system's temp directory when
// empty), named after the computation.
func makeWorkDir(root string, name string) (string, error) {
	dir, err := os.MkdirTemp(root, strings.ReplaceAll(name, " ", "-")+"-")
	if err != nil {
		return "", fmt.Errorf("make the run's working directory: %w", err)
	}
	return dir, nil
}

func (j *Job) removeWorkDir(dir string) {
	if err := os.RemoveAll(dir); err != nil {
		j.logger.Warn("remove the run's working directory failed", "dir", dir, "err", err)
	}
}
