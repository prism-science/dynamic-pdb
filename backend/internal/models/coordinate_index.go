package models

import (
	"time"

	"github.com/google/uuid"
)

// CoordinateIndexStatus is how far the coordinate-index job got with one model file.
type CoordinateIndexStatus string

const (
	// CoordinateIndexStatusPending: not read yet, waiting for a retry, or queued again because
	// newer entry FASTA records appeared.
	CoordinateIndexStatusPending CoordinateIndexStatus = "pending"
	CoordinateIndexStatusDone    CoordinateIndexStatus = "done"
	// CoordinateIndexStatusFailed: the file could not be read after the job's last attempt.
	CoordinateIndexStatusFailed CoordinateIndexStatus = "failed"
)

var CoordinateIndexStatuses = []CoordinateIndexStatus{
	CoordinateIndexStatusPending,
	CoordinateIndexStatusDone,
	CoordinateIndexStatusFailed,
}

func (status CoordinateIndexStatus) Validate() error {
	switch status {
	case CoordinateIndexStatusPending, CoordinateIndexStatusDone, CoordinateIndexStatusFailed:
		return nil
	default:
		return unknownValueError("coordinate index status", status, CoordinateIndexStatuses)
	}
}

// ChainLengthSource names where a chain's deposited length came from: the file itself
// (cif.ChainLengthSource), or the entry's FASTA record naming the chain.
type ChainLengthSource string

const (
	ChainLengthSourceEntityPolySeq ChainLengthSource = "entity_poly_seq"
	ChainLengthSourceSeqres        ChainLengthSource = "seqres"
	// ChainLengthSourceFASTAAuthChain: the record whose header names the chain as author chain
	// ("Chains A, B" or "Chain C[auth A]").
	ChainLengthSourceFASTAAuthChain ChainLengthSource = "fasta_auth_chain"
	// ChainLengthSourceFASTALabelChain: no record names the chain as author chain, and one names
	// it as label chain ("Chain A[auth C]"): computed files often keep the label chain IDs.
	ChainLengthSourceFASTALabelChain ChainLengthSource = "fasta_label_chain"
)

var ChainLengthSources = []ChainLengthSource{
	ChainLengthSourceEntityPolySeq,
	ChainLengthSourceSeqres,
	ChainLengthSourceFASTAAuthChain,
	ChainLengthSourceFASTALabelChain,
}

func (source ChainLengthSource) Validate() error {
	switch source {
	case ChainLengthSourceEntityPolySeq, ChainLengthSourceSeqres,
		ChainLengthSourceFASTAAuthChain, ChainLengthSourceFASTALabelChain:
		return nil
	default:
		return unknownValueError("chain length source", source, ChainLengthSources)
	}
}

// ProteinSource names the test that decided whether a chain is a protein chain
// (cif.ProteinSource).
type ProteinSource string

const (
	// ProteinSourceEntityPolyType: the _entity_poly.type of the chain's entity; polypeptide(L)
	// and polypeptide(D) are protein.
	ProteinSourceEntityPolyType ProteinSource = "entity_poly_type"
	// ProteinSourceResidueMajority: the file states no polymer type for the chain, so more than
	// half of its modeled residues must have a peptide CCD type.
	ProteinSourceResidueMajority ProteinSource = "residue_majority"
)

var ProteinSources = []ProteinSource{
	ProteinSourceEntityPolyType,
	ProteinSourceResidueMajority,
}

func (source ProteinSource) Validate() error {
	switch source {
	case ProteinSourceEntityPolyType, ProteinSourceResidueMajority:
		return nil
	default:
		return unknownValueError("protein source", source, ProteinSources)
	}
}

// IndexedChain is one author chain of a model file's first model, as the coordinate-index job
// stores it.
type IndexedChain struct {
	AuthAsymID string
	// EntityID is empty when the file states no entity.
	EntityID string
	// DepositedLength and LengthSource are both nil when no source gives a length.
	DepositedLength *int
	LengthSource    *ChainLengthSource
	ModeledResidues int
	Protein         bool
	ProteinSource   ProteinSource
}

// CoordinateIndexSet is what the coordinate-index job read from one model file. It belongs to the
// artifact, so every model revision with that file shares it.
type CoordinateIndexSet struct {
	ArtifactID uuid.UUID
	Status     CoordinateIndexStatus
	// Fill is set for a set the one-time fill queued.
	Fill bool
	// ReaderVersion is cif.CoordinateIndexVersion of a done set's read.
	ReaderVersion *string
	Warnings      []string
	Attempts      int
	LastError     *string
	ReadAt        *time.Time
	// FASTAEntryIDs are the entries of the models that used the file when it was read, in ID order.
	FASTAEntryIDs []string
	// Chains are in AuthAsymID order.
	Chains []IndexedChain
	// Conformers is nil until the file is read with conformer counts.
	Conformers *FileConformers
	// MemberCount is how many whole-model states the last read found (cif.Members), 2 or more;
	// nil for fewer, when the read could not tell, or for a read before reader 1.2.0.
	MemberCount *int
}

// ConformerScope says whether a model file got conformer counts (cif.ConformerCounts).
type ConformerScope string

const (
	// ConformerScopeCounted: the file's residues were counted.
	ConformerScopeCounted ConformerScope = "counted"
	// ConformerScopeEnsembleModelFrames: the file has more than one model frame. Ensembles get no
	// conformer counts.
	ConformerScopeEnsembleModelFrames ConformerScope = "ensemble_model_frames"
	// ConformerScopeEnsembleModelType: the latest revision using the file of one of its models is an
	// Ensemble or has member_count.
	ConformerScopeEnsembleModelType ConformerScope = "ensemble_model_type"
)

var ConformerScopes = []ConformerScope{
	ConformerScopeCounted,
	ConformerScopeEnsembleModelFrames,
	ConformerScopeEnsembleModelType,
}

func (scope ConformerScope) Validate() error {
	switch scope {
	case ConformerScopeCounted, ConformerScopeEnsembleModelFrames, ConformerScopeEnsembleModelType:
		return nil
	default:
		return unknownValueError("conformer scope", scope, ConformerScopes)
	}
}

// ResidueKey names how a model file's residues were told apart (cif.ResidueKey).
type ResidueKey string

const (
	// ResidueKeyLabel: label chain + label residue number + residue type.
	ResidueKeyLabel ResidueKey = "label"
	// ResidueKeyMapped: the file's residues without label numbering were given it through the
	// entry's deposited mmCIF (_pdbx_poly_seq_scheme); every residue is keyed by label numbering.
	ResidueKeyMapped ResidueKey = "mapped"
	// ResidueKeyAuthor: author chain + residue number + insertion code + residue type, for files
	// without label numbering that no mapping covered.
	ResidueKeyAuthor ResidueKey = "author"
	// ResidueKeyMixed: some residues by label numbering (from the file or mapped), some by author
	// numbering.
	ResidueKeyMixed ResidueKey = "mixed"
)

var ResidueKeys = []ResidueKey{ResidueKeyLabel, ResidueKeyMapped, ResidueKeyAuthor, ResidueKeyMixed}

func (key ResidueKey) Validate() error {
	switch key {
	case ResidueKeyLabel, ResidueKeyMapped, ResidueKeyAuthor, ResidueKeyMixed:
		return nil
	default:
		return unknownValueError("residue key", key, ResidueKeys)
	}
}

// ResidueMapping is how a read with conformer counts mapped the residues its file writes without
// label numbering (PDB format) to label numbering through the entry's deposited mmCIF.
type ResidueMapping string

const (
	// ResidueMappingMapped: the deposited mmCIF's _pdbx_poly_seq_scheme was read and applied.
	ResidueMappingMapped ResidueMapping = "mapped"
	// ResidueMappingNoDepositedModel: the file's models had no single entry with an active
	// Deposited model (or that model's file is the file itself). The entry may gain one.
	ResidueMappingNoDepositedModel ResidueMapping = "no_deposited_model"
	// ResidueMappingDepositedUnavailable: the deposited file could not be located, opened or read
	// to the end, as before the checksum job copies an archive file. A later copy can change that.
	ResidueMappingDepositedUnavailable ResidueMapping = "deposited_unavailable"
	// ResidueMappingDepositedUnusable: the deposited file is not mmCIF, has no usable scheme or is
	// over the read limit.
	ResidueMappingDepositedUnusable ResidueMapping = "deposited_unusable"
)

var ResidueMappings = []ResidueMapping{
	ResidueMappingMapped, ResidueMappingNoDepositedModel, ResidueMappingDepositedUnavailable, ResidueMappingDepositedUnusable,
}

func (mapping ResidueMapping) Validate() error {
	switch mapping {
	case ResidueMappingMapped, ResidueMappingNoDepositedModel, ResidueMappingDepositedUnavailable, ResidueMappingDepositedUnusable:
		return nil
	default:
		return unknownValueError("residue mapping", mapping, ResidueMappings)
	}
}

// FileResidueMapping is how a read mapped residue numbering (Outcome), and when it looked for the
// entry's deposited mmCIF (CheckedAt): a Deposited model or copy that comes after that time can
// change a no_deposited_model or deposited_unavailable outcome.
type FileResidueMapping struct {
	Outcome   ResidueMapping
	CheckedAt time.Time
}

// ResidueMappingRetries says which recorded mapping outcomes RequeueForDepositedFiles retries: the
// conformer counts' (on the file's set) while the job stores counts, and the residue rows' while it
// stores rows. A read only rewrites the outcome of what it stores, so a file queued for an outcome
// the job no longer writes would keep that outcome and be queued again on every run.
type ResidueMappingRetries struct {
	Counts      bool
	ResidueRows bool
}

// ResidueConformerCount is how many residues of a type have a number of conformers in a model file.
type ResidueConformerCount struct {
	ResidueType    string
	ConformerCount int
	Residues       int
}

// ConformerCountsRead is the conformer scope the last read of a model file stored, and when that read
// was: what the residue search counts the file by. Residue rows the same read stored have the same
// read time.
type ConformerCountsRead struct {
	Scope  ConformerScope
	ReadAt time.Time
}

// FileConformers is what the coordinate-index job stored about the conformers of a model file at
// its last read with conformer counts.
type FileConformers struct {
	// Version is cif.ResidueCountVersion of that read.
	Version string
	Scope   ConformerScope
	// Key, Residues and MultiConformerResidues are nil for an ensemble; Key also when the file has
	// no polymer residues.
	Key                    *ResidueKey
	Residues               *int
	MultiConformerResidues *int
	// ReadAsEnsembleType is set when a model using the file was an Ensemble at that read.
	ReadAsEnsembleType bool
	// Mapping is how that read mapped residues without label numbering; nil when it had none to map
	// (an ensemble, or every residue label-numbered).
	Mapping *FileResidueMapping
	// Counts are in (ResidueType, ConformerCount) order; empty for an ensemble.
	Counts []ResidueConformerCount
}

// RequeuedSetsPage is one page of coordinate index sets, in artifact order, that the conformer
// fill sent back to pending. Scanned counts the sets in the page, Requeued those sent back, and
// LastArtifactID is where the next page starts; it is uuid.Nil for an empty page.
type RequeuedSetsPage struct {
	Scanned        int
	Requeued       int64
	LastArtifactID uuid.UUID
}

// DepositedFile is the deposited mmCIF of the entry of a model file's models: the active Deposited
// model's file, with the checksum job's copy of it when there is one. The job reads its
// _pdbx_poly_seq_scheme to give residues without label numbering their label numbering
// (researchers' answer of 17 Nov, Q2).
type DepositedFile struct {
	ArtifactID uuid.UUID
	EntryID    string
	URI        *string
	Format     *string
	CopyStatus *CopyStatus
	StoredURI  *string
}

// FileModel is the model a model file was uploaded for, and its entry: the coordinate-index job
// stores the file's member report next to that model's files.
type FileModel struct {
	EntryID string
	ModelID string
}

// CoordinateIndexClaim is a pending set the job took, with what it needs to read the file.
type CoordinateIndexClaim struct {
	ArtifactID uuid.UUID
	Name       string
	// URI is the artifact's own file.
	URI    *string
	Format *string
	// CopyStatus and StoredURI are the checksum job's copy of an external file (an archive model
	// file on RCSB): the file is read from StoredURI when CopyStatus is copied. CopyStatus is nil
	// until the checksum job has read the file.
	CopyStatus *CopyStatus
	StoredURI  *string
	// Attempts counts this claim.
	Attempts int
}

// ModelFileFASTA is what the entries of a model file's models say about its chains: the FASTA
// records of each entry's active revision.
type ModelFileFASTA struct {
	// EntryIDs are the entries of the models whose revisions use the file, in ID order.
	EntryIDs []string
	// Records are the active revisions' FASTA records of all of those entries.
	Records []FASTARecordLength
}

// FASTARecordLength is one stored FASTA record: its header and its sequence's length.
type FASTARecordLength struct {
	EntryID string
	Header  string
	Length  int
}
