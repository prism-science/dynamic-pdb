package jobs

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"dynamic-pdb/backend/internal/modelfiles"
	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/lib/cif"
)

// noDepositedFileWarning is stored with a file whose residues without label numbering stay keyed by
// author numbering because its entry has no deposited mmCIF to map them through.
const noDepositedFileWarning = "residue numbering not mapped to label numbering: the entry of the file's models has no active Deposited model (or the file's models belong to several entries)"

// residueMapping is one deposited mmCIF's mapping, or why it could not be read. The job keeps them
// for the run (residueMappings), so the models of one entry read it once; a deposited_unavailable
// one is not kept, since a copy may come during the run. outcome is what the read records: mapped,
// or why not.
type residueMapping struct {
	mapping cif.ResidueMapping
	problem string
	outcome models.ResidueMapping
}

// maxCachedMappedResidues bounds the author residues the run's mappings hold together: one mapping
// may hold up to maxSequencePositions (200,000) residues, about 150 bytes each, and a run reads up to
// 500 files. Past it the cache starts over, so a run keeps under about 30 MB of mappings.
const maxCachedMappedResidues = 200_000

// residueMappings caches the run's mappings by deposited file, within maxCachedMappedResidues.
type residueMappings struct {
	byFile   map[uuid.UUID]residueMapping
	residues int
}

func newResidueMappings() *residueMappings {
	return &residueMappings{byFile: map[uuid.UUID]residueMapping{}}
}

func (c *residueMappings) get(artifactID uuid.UUID) (residueMapping, bool) {
	mapping, known := c.byFile[artifactID]
	return mapping, known
}

func (c *residueMappings) put(artifactID uuid.UUID, mapping residueMapping) {
	size := mapping.mapping.Len()
	if c.residues+size > maxCachedMappedResidues {
		c.byFile = map[uuid.UUID]residueMapping{}
		c.residues = 0
	}
	if size > maxCachedMappedResidues {
		return
	}
	c.byFile[artifactID] = mapping
	c.residues += size
}

// residueNumbering is how a read's residue numbering was mapped. mapping is the outcome and when the
// read looked for the deposited mmCIF, which the save records (nil when nothing needed a mapping).
// depositedFile is the deposited mmCIF the mapping came from or was tried on (nil when the entry had
// none), which the residue rows' run names.
type residueNumbering struct {
	mapping       *models.FileResidueMapping
	depositedFile *uuid.UUID
}

// mapResidues gives the residues a read keys by author numbering (PDB format, rows without
// label_seq_id) label numbering through the entry's deposited mmCIF, as the researchers asked on 17
// Nov (Q2), and records the key it ends with. Only when what the read stores can change: conformer
// counts are stored and the file is not an ensemble (more than one frame), which gets no counts; or
// the read stores residue rows (withRows), which need label numbering, ensembles included. When no
// mapping can be had, the residues stay keyed by author numbering, with a warning saying why. The
// save records how the mapping went (residueNumbering), so the file can be read again once its
// entry's deposited mmCIF becomes usable after the lookup (RequeueForDepositedFiles). It fails when
// the database lookup does, or when ctx (the claim's read deadline) ends during the deposited file's
// read: the claim is then tried again, rather than saved without its mapping.
func (j *CoordinateIndexJob) mapResidues(
	ctx context.Context,
	claim models.CoordinateIndexClaim,
	read cif.CoordinateIndex,
	withRows bool,
) (cif.CoordinateIndex, residueNumbering, error) {
	countsNeedIt := j.cfg.ResidueCounts && !read.Conformers.MultipleModelFrames
	if (!countsNeedIt && !withRows) || read.Conformers.AuthorKeyedResidues == 0 {
		return read, residueNumbering{}, nil
	}
	// Taken before the lookup: what the lookup and the file's read see is at least this recent.
	checkedAt := j.now()
	deposited, err := j.queue.DepositedFileOf(ctx, claim.ArtifactID)
	if err != nil {
		return read, residueNumbering{}, fmt.Errorf("find the entry's deposited mmCIF: %w", err)
	}
	if deposited == nil {
		read.Warnings = append(read.Warnings, noDepositedFileWarning)
		return read, residueNumbering{
			mapping: &models.FileResidueMapping{Outcome: models.ResidueMappingNoDepositedModel, CheckedAt: checkedAt},
		}, nil
	}
	depositedFile := deposited.ArtifactID
	numbering := func(outcome models.ResidueMapping) residueNumbering {
		return residueNumbering{
			mapping:       &models.FileResidueMapping{Outcome: outcome, CheckedAt: checkedAt},
			depositedFile: &depositedFile,
		}
	}
	mapping, known := j.mappings.get(deposited.ArtifactID)
	if !known {
		mapping = j.readMapping(ctx, *deposited)
		if err := ctx.Err(); err != nil {
			return read, residueNumbering{}, fmt.Errorf("read the entry's deposited mmCIF %s: %w", deposited.ArtifactID, err)
		}
		if mapping.outcome != models.ResidueMappingDepositedUnavailable {
			j.mappings.put(deposited.ArtifactID, mapping)
		}
	}
	if mapping.problem != "" {
		read.Warnings = append(read.Warnings, fmt.Sprintf("residue numbering not mapped to label numbering: the deposited mmCIF (artifact %s) %s", deposited.ArtifactID, mapping.problem))
		return read, numbering(mapping.outcome), nil
	}
	read = read.Mapped(mapping.mapping)
	read.Warnings = append(read.Warnings, read.Conformers.MappingWarnings()...)
	return read, numbering(models.ResidueMappingMapped), nil
}

// readMapping reads the _pdbx_poly_seq_scheme of a deposited mmCIF from our bucket (or the checksum
// job's copy of it), within ctx's deadline.
func (j *CoordinateIndexJob) readMapping(ctx context.Context, deposited models.DepositedFile) residueMapping {
	key, _, err := modelfiles.StoredKey(j.files, modelfiles.Location{
		URI:        deposited.URI,
		CopyStatus: deposited.CopyStatus,
		StoredURI:  deposited.StoredURI,
	})
	if err != nil {
		return residueMapping{problem: fmt.Sprintf("could not be located: %v", err), outcome: models.ResidueMappingDepositedUnavailable}
	}
	file, err := j.files.Open(ctx, key)
	if err != nil {
		return residueMapping{problem: fmt.Sprintf("could not be opened: %v", err), outcome: models.ResidueMappingDepositedUnavailable}
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			j.logger.Warn("close deposited file failed", "artifact_id", deposited.ArtifactID, "err", closeErr)
		}
	}()
	// Only what the file says is unusable (not mmCIF, no scheme, over the read limit). Any failure to
	// open or read it may be the stream (a reset connection, a cut-off read), so it is unavailable:
	// not kept for the run, and read again on the entry's next copy or Deposited revision.
	body, format, err := modelfiles.OpenStructure(file, deposited.Format)
	if err != nil {
		return residueMapping{problem: fmt.Sprintf("could not be opened: %v", err), outcome: models.ResidueMappingDepositedUnavailable}
	}
	if format != cif.FormatMMCIF {
		return residueMapping{problem: "is not an mmCIF file", outcome: models.ResidueMappingDepositedUnusable}
	}
	mapping, err := cif.ReadResidueMapping(ctx, body)
	switch {
	case errors.Is(err, cif.ErrNoResidueMapping):
		return residueMapping{problem: "has no _pdbx_poly_seq_scheme", outcome: models.ResidueMappingDepositedUnusable}
	case errors.Is(err, cif.ErrCoordinateIndexLimit):
		return residueMapping{problem: fmt.Sprintf("could not be read: %v", err), outcome: models.ResidueMappingDepositedUnusable}
	case err != nil:
		return residueMapping{problem: fmt.Sprintf("could not be read: %v", err), outcome: models.ResidueMappingDepositedUnavailable}
	default:
		return residueMapping{mapping: mapping, outcome: models.ResidueMappingMapped}
	}
}
