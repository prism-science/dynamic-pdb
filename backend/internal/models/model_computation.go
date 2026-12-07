package models

import (
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// ModelComputationKind is a kind of per-model computation in the model_computations queue.
type ModelComputationKind string

const (
	// ModelComputationKindRSCC is the whole-model RSCC (CC_mask) the model-rscc job computes.
	ModelComputationKindRSCC ModelComputationKind = "model_rscc"
	// ModelComputationKindMolProbity is the MolProbity score, and the clashscore where a model has
	// none, the model-rscc job's MolProbity calculator computes.
	ModelComputationKindMolProbity ModelComputationKind = "molprobity"
)

var ModelComputationKinds = []ModelComputationKind{ModelComputationKindRSCC, ModelComputationKindMolProbity}

// MolProbityRunName names the MolProbity calculator's runs. A clashscore or molprobity_score is the
// calculator's own when its run has this name: it replaces only its own values, never an archive,
// depositor or uploaded one.
const MolProbityRunName = "MolProbity validation (mmtbx)"

// HeldMetric is a metric a model's active revision holds for one key, as a computation sees it.
type HeldMetric struct {
	ID uuid.UUID
	// Ours: the computation made it (its run is the computation's).
	Ours bool
	// Kept: the computation leaves it as it is, because it came from elsewhere (an archive, a
	// depositor, an upload), or it is the computation's own and current: from the pinned software
	// and the revision's coordinate file. A metric that is not kept is the computation's own value
	// from another coordinate file or software version: the computation replaces it.
	Kept bool
}

// MolProbityTarget is what the MolProbity calculator needs to know about a model's active revision
// beyond its claim: what kind of model it is and the two metrics it may write.
type MolProbityTarget struct {
	// ModelType and Origin are the revision's model_type and origin; nil when it states none.
	ModelType       *string
	Origin          *string
	MolProbityScore *HeldMetric
	Clashscore      *HeldMetric
}

// IsArchiveModel reports whether the revision is an archive deposition
// (ModelMetadata.IsArchiveModel), whose archive metrics only the archive sync writes.
func (target MolProbityTarget) IsArchiveModel() bool {
	metadata := ModelMetadata{}
	if target.ModelType != nil {
		metadata.ModelType = new(StructureModelType(*target.ModelType))
	}
	if target.Origin != nil {
		metadata.Origin = new(ModelOrigin(*target.Origin))
	}
	return metadata.IsArchiveModel()
}

// WritesClashscore reports whether the MolProbity calculator writes the revision's clashscore: on
// every model but an archive model, whose clashscore stays the archive sync's even where the
// archive gives none. Its SQL form is writesClashscore in internal/db/molprobity_computations.go;
// the two change together.
func (target MolProbityTarget) WritesClashscore() bool {
	return !target.IsArchiveModel()
}

func (kind ModelComputationKind) Validate() error {
	switch kind {
	case ModelComputationKindRSCC, ModelComputationKindMolProbity:
		return nil
	default:
		return unknownValueError("model computation kind", kind, ModelComputationKinds)
	}
}

// ModelComputationStatus is where a model_computations row stands.
type ModelComputationStatus string

const (
	ModelComputationStatusPending ModelComputationStatus = "pending"
	ModelComputationStatusDone    ModelComputationStatus = "done"
	// ModelComputationStatusNoValue: the model's files cannot give a value; a rerun on the same
	// file gives the same answer.
	ModelComputationStatusNoValue ModelComputationStatus = "no_value"
	ModelComputationStatusFailed  ModelComputationStatus = "failed"
)

var ModelComputationStatuses = []ModelComputationStatus{
	ModelComputationStatusPending,
	ModelComputationStatusDone,
	ModelComputationStatusNoValue,
	ModelComputationStatusFailed,
}

func (status ModelComputationStatus) Validate() error {
	switch status {
	case ModelComputationStatusPending,
		ModelComputationStatusDone,
		ModelComputationStatusNoValue,
		ModelComputationStatusFailed:
		return nil
	default:
		return unknownValueError("model computation status", status, ModelComputationStatuses)
	}
}

// ComputationSoftware is the program and version a computation's values come from. The queue
// treats a value as current only when it came from the job's pinned software.
type ComputationSoftware struct {
	Name    string
	Version string
}

func (software ComputationSoftware) Validate() error {
	if software.Name == "" || software.Version == "" {
		return errors.New("computation software: name and version are required")
	}
	return nil
}

// ComputationFile is a file a computation reads, with where its bytes may be: the artifact's own
// file, or the checksum job's copy of an external one (CopyStatus copied, at StoredURI).
type ComputationFile struct {
	ArtifactID uuid.UUID
	Name       string
	Format     *string
	URI        *string
	CopyStatus *CopyStatus
	StoredURI  *string
}

// ModelComputationClaim is a claimed row and the model as it is when it was claimed. The fields
// that can be missing are nil, so the job can say which one stops the computation.
type ModelComputationClaim struct {
	ModelID string
	Kind    ModelComputationKind
	// ClaimID is this claim's token: the job records a result only while the row still carries it.
	ClaimID  uuid.UUID
	Attempts int
	// QueuedFileID is the coordinate file the row was queued for. A result about a model that no
	// longer has a coordinate file is recorded against it.
	QueuedFileID uuid.UUID
	EntryID      string
	EntryActive  bool
	ModelActive  bool
	// Method is the active entry revision's structure method; nil when it states none.
	Method *string
	// PDBID is the active entry revision's PDB ID; nil when it has none.
	PDBID *string
	// RevisionID is the model's active revision; nil when it has none.
	RevisionID *uuid.UUID
	// ModelFile is the active revision's primary (coordinate) file.
	ModelFile *ComputationFile
	// DataFile is the entry's deposited structure-factor file (https://files.rcsb.org/download/
	// <PDB ID>-sf.cif) when the active revision links it.
	DataFile *ComputationFile
	// RSCCMetricID is the active revision's rscc metric, if it has one.
	RSCCMetricID *uuid.UUID
	// CurrentRSCCMetricID is the active revision's rscc metric when it is current: computed by the
	// pinned software from the revision's coordinate file and deposited structure factors. The
	// model then no longer needs a value (it got one while its row waited), unless Rescore.
	CurrentRSCCMetricID *uuid.UUID
	// Rescore: the row was set by hand to replace even a current value.
	Rescore bool
}

// ModelComputationResult is how the job finishes a claimed row.
type ModelComputationResult struct {
	Status ModelComputationStatus
	// Reason is set for no_value and failed: a short code the job's summary counts by.
	Reason string
	// Detail is free text: what the program said.
	Detail string
	// ModelArtifactID is the coordinate file the result is about.
	ModelArtifactID uuid.UUID
	// ModelRevisionID is the revision the job wrote; set for done.
	ModelRevisionID *uuid.UUID
	FinishedAt      time.Time
}

// Validate checks that the result finishes a row: done with the written revision, no_value or
// failed with a reason.
func (result ModelComputationResult) Validate() error {
	if result.ModelArtifactID == uuid.Nil {
		return fmt.Errorf("model computation result: no model file")
	}
	switch result.Status {
	case ModelComputationStatusDone:
		if result.ModelRevisionID == nil || result.Reason != "" {
			return fmt.Errorf("model computation result: done needs the written revision and no reason")
		}
		return nil
	case ModelComputationStatusNoValue, ModelComputationStatusFailed:
		if result.Reason == "" || result.ModelRevisionID != nil {
			return fmt.Errorf("model computation result: %s needs a reason and no revision", result.Status)
		}
		return nil
	case ModelComputationStatusPending:
		return fmt.Errorf("model computation result: pending does not finish a row")
	default:
		return fmt.Errorf("model computation result: %w", result.Status.Validate())
	}
}

// ModelComputationCount is how many rows of a kind have a status and reason.
type ModelComputationCount struct {
	Status ModelComputationStatus
	Reason string
	Count  int64
}
