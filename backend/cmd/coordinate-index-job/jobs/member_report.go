package jobs

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/google/uuid"

	"dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/services/cdn"
	"dynamic-pdb/lib/cif"
)

// memberReportFilename names the member report of a read: CSV, gzip.
const memberReportFilename = "residue-member-report.csv.gz"

// memberReportColumns are the member report's columns: the keys wwPDB gives the rows of its
// validation report (_pdbx_vrpt_model_instance), then the residue's values in the member
// (cif.MemberRow) under the names of its _pdbx_vrpt_model_instance_geometry items.
var memberReportColumns = []string{
	"PDB_model_num", "label_asym_id", "label_seq_id", "label_comp_id", "label_alt_id", "OWAB", "average_occupancy",
}

// memberReportNoModelWarning is the read warning for a member report with nowhere to be stored.
const memberReportNoModelWarning = "the member report was not written: no model uses the file"

// MemberReport is a read's member report, uploaded to our bucket: the artifact to record it as and
// how many rows it has.
type MemberReport struct {
	File models.Artifact
	Rows int
}

// memberReport writes and uploads the member report of a read's residue rows, next to the files of
// the model the file was uploaded for. It returns nil, with the warning to record, when the read has
// no report to write: a file with one model frame (no warning), a file with more residue and frame
// pairs than a read keeps, or a file no model uses. A failed upload is an error, so the read is
// tried again.
func (j *CoordinateIndexJob) memberReport(ctx context.Context, claim models.CoordinateIndexClaim, rows cif.ResidueRows) (*MemberReport, string, error) {
	if warning := rows.MemberRowsWarning(); warning != "" {
		return nil, warning, nil
	}
	content, count, err := encodeMemberReport(rows)
	if err != nil {
		return nil, "", err
	}
	if count == 0 {
		return nil, "", nil
	}
	model, err := j.queue.ModelOfFile(ctx, claim.ArtifactID)
	if err != nil {
		return nil, "", fmt.Errorf("find the model of the file: %w", err)
	}
	if model == nil {
		return nil, memberReportNoModelWarning, nil
	}
	file, err := j.uploadMemberReport(ctx, *model, content)
	if err != nil {
		return nil, "", err
	}
	return &MemberReport{File: file, Rows: count}, "", nil
}

// encodeMemberReport writes the member report as gzip CSV, a header row first. It returns the
// file and how many rows it has besides the header: none for a file with one model frame.
func encodeMemberReport(rows cif.ResidueRows) ([]byte, int, error) {
	var content bytes.Buffer
	compressed := gzip.NewWriter(&content)
	table := csv.NewWriter(compressed)
	if err := table.Write(memberReportColumns); err != nil {
		return nil, 0, fmt.Errorf("write the member report header: %w", err)
	}
	count := 0
	for row := range rows.MemberRows() {
		record := []string{
			row.ModelNum, row.LabelAsymID, strconv.Itoa(row.LabelSeqID), row.LabelCompID, row.AltID,
			reportValue(row.OWAB), reportValue(row.AverageOccupancy),
		}
		if err := table.Write(record); err != nil {
			return nil, 0, fmt.Errorf("write member report row %d: %w", count+1, err)
		}
		count++
	}
	table.Flush()
	if err := table.Error(); err != nil {
		return nil, 0, fmt.Errorf("write the member report: %w", err)
	}
	if err := compressed.Close(); err != nil {
		return nil, 0, fmt.Errorf("compress the member report: %w", err)
	}
	return content.Bytes(), count, nil
}

// reportValue writes a value to 3 decimals; empty when it is missing.
func reportValue(value *float64) string {
	if value == nil {
		return ""
	}
	return strconv.FormatFloat(*value, 'f', 3, 64)
}

// uploadMemberReport stores a member report under a new artifact of the model and returns the
// artifact to record.
func (j *CoordinateIndexJob) uploadMemberReport(ctx context.Context, model models.FileModel, content []byte) (models.Artifact, error) {
	artifactID, err := uuid.NewV7()
	if err != nil {
		return models.Artifact{}, fmt.Errorf("new artifact id: %w", err)
	}
	key, err := j.files.CopyKey(cdn.FileUpload{
		EntryID:          model.EntryID,
		ModelID:          model.ModelID,
		ArtifactID:       artifactID.String(),
		OriginalFilename: memberReportFilename,
	})
	if err != nil {
		return models.Artifact{}, fmt.Errorf("member report key: %w", err)
	}
	writer, err := j.files.NewWriter(ctx, key)
	if err != nil {
		return models.Artifact{}, fmt.Errorf("start the member report upload: %w", err)
	}
	if _, err := io.Copy(writer, bytes.NewReader(content)); err != nil {
		return models.Artifact{}, errors.Join(fmt.Errorf("upload the member report: %w", err), writer.Abort())
	}
	if err := writer.Complete(); err != nil {
		return models.Artifact{}, fmt.Errorf("complete the member report upload: %w", err)
	}
	uri, err := j.files.URL(key)
	if err != nil {
		return models.Artifact{}, fmt.Errorf("member report url: %w", err)
	}
	digest := sha256.Sum256(content)
	sha := hex.EncodeToString(digest[:])
	format := "csv.gz"
	size := int64(len(content))
	return models.Artifact{
		ID:        artifactID,
		Name:      memberReportFilename,
		Level:     models.ArtifactLevelL3,
		Type:      models.ArtifactTypeOther,
		URI:       &uri,
		SHA256:    &sha,
		Format:    &format,
		SizeBytes: &size,
		Metadata:  map[string]any{},
		CreatedBy: uuid.MustParse(models.SystemUserID),
	}, nil
}
