package models

import (
	"time"

	"github.com/google/uuid"

	"dynamic-pdb/backend/internal/residuevalues"
)

// ResidueValueSet is one producer's residue rows of a model file (residue_value_sets), with what the
// API returns as the source of their values: the run's software, rule version and parameters, and
// the file's checksum.
type ResidueValueSet struct {
	ArtifactID   uuid.UUID
	Producer     residuevalues.Producer
	RunID        uuid.UUID
	RulesVersion string
	ReadAt       time.Time
	// Residues and ConformerRows count the whole-residue and conformer rows; UnnumberedResidues the
	// residues the read left out for lack of label numbering.
	Residues           int
	ConformerRows      int
	UnnumberedResidues int
	// Mapping is how the read mapped author numbering through the entry's deposited mmCIF; nil
	// when nothing needed it.
	Mapping *FileResidueMapping
	Rows    []residuevalues.Row
	// SoftwareName, SoftwareVersion and Parameters are the run's.
	SoftwareName    *string
	SoftwareVersion *string
	Parameters      map[string]any
	// ArtifactSHA256 is the model file's checksum as its artifact records it; nil when none is.
	ArtifactSHA256 *string
}

// DepositedResidueRows is the residue data an entry's Deposited model revision holds itself (the
// archive sync's rows, or a person's), with where they came from: what a model of the entry whose
// rows Dynamic PDB derives from its file takes uniprot_position from.
type DepositedResidueRows struct {
	ModelRevisionID uuid.UUID
	Rows            []ResidueData
	// Source is the revision's field source for /metadata/residue_data; nil when none is recorded
	// (revisions stored before sources were recorded were imported from the archive).
	Source *FieldSource
}
