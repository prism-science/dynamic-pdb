package cif

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

// CoordinateIndexVersion identifies the rules of ReadCoordinateIndex. The coordinate-index job
// stores it with every read; bump it when what the index holds changes, so stored reads can be
// told apart and read again. 1.1.0: a chain whose entity has an _entity_poly.type is a protein
// chain by that type. 1.2.0: the index holds the file's ensemble members (Members).
const CoordinateIndexVersion = "1.2.0"

// ChainLengthSource names where a chain's deposited sequence length was read in the file.
type ChainLengthSource string

const (
	// LengthFromEntityPolySeq: the distinct positions of the chain's entity in _entity_poly_seq.
	LengthFromEntityPolySeq ChainLengthSource = "entity_poly_seq"
	// LengthFromSeqres: the residue names of the chain's SEQRES records (PDB format).
	LengthFromSeqres ChainLengthSource = "seqres"
)

// ProteinSource names the test that decided whether a chain is a protein chain.
type ProteinSource string

const (
	// ProteinFromEntityPolyType: the _entity_poly.type of the chain's entity; polypeptide(L) and
	// polypeptide(D) are protein.
	ProteinFromEntityPolyType ProteinSource = "entity_poly_type"
	// ProteinFromResidueMajority: the file states no polymer type for the chain (PDB format,
	// computed mmCIF files), so more than half of its modeled residues must have a peptide CCD
	// type.
	ProteinFromResidueMajority ProteinSource = "residue_majority"
)

// proteinPolymerTypes are the _entity_poly.type values of protein entities, lower case.
var proteinPolymerTypes = map[string]bool{"polypeptide(l)": true, "polypeptide(d)": true}

// IndexedChain is one author chain of the first model of a structure file.
type IndexedChain struct {
	// AuthAsymID is the author chain: _atom_site.auth_asym_id, or PDB column 22. Phenix-written
	// mmCIF gives some modified residues a label chain of their own; they stay in their author
	// chain here.
	AuthAsymID string
	// EntityID is the label_entity_id most of the chain's residues have; empty when the file
	// states none (PDB format, most computed mmCIF files).
	EntityID string
	// DepositedLength is the chain's sequence length as the file states it, 0 when it does not;
	// LengthSource says where it was read, empty when it is 0.
	DepositedLength int
	LengthSource    ChainLengthSource
	// ModeledResidues counts the chain's polymer residues with coordinates: distinct author
	// residue numbers and insertion codes, so two residue types at one position count once.
	ModeledResidues int
	// Protein is set for a protein chain, as ProteinSource decided: by the _entity_poly.type of
	// the chain's entity when the file states it, else when more than half of the modeled residues
	// have a peptide CCD type.
	Protein       bool
	ProteinSource ProteinSource
}

// CoordinateIndex is what ReadCoordinateIndex found in one file.
type CoordinateIndex struct {
	// Chains are in AuthAsymID order.
	Chains []IndexedChain
	// Conformers counts the alternate conformations of the first model's polymer residues, residues
	// without label numbering keyed by author numbering; ConformersMapped recounts with a mapping.
	Conformers ConformerCounts
	// Members is how many whole-model states the file holds (fileMembers); nil for fewer than two.
	// A residue mapping does not change it.
	Members  *Members
	Warnings []string

	conformerTally      *conformerAccumulator
	multipleModelFrames bool
	// mapping is the residue mapping Mapped applied; nil when none was.
	mapping *ResidueMapping
	// rmsf holds the RMSF of each residue across the file's members, by the key the conformer
	// counts read it under (conformerResidueKey); nil when the file has fewer than two members or
	// the RMSF was left out (rmsfAccumulator.residueValues).
	rmsf map[string]residueRMSF
}

// ConformersMapped recounts the conformers with the residues the file keys by author numbering given
// label numbering where mapping knows them (the researchers' answer of 17 Nov, Q2). The counts of a
// residue do not change; its identity, the row it may merge with and the recorded key do.
func (index CoordinateIndex) ConformersMapped(mapping ResidueMapping) ConformerCounts {
	if index.conformerTally == nil {
		return index.Conformers
	}
	return index.conformerTally.counts(index.multipleModelFrames, &mapping)
}

// Mapped is the index with the residues the file keys by author numbering given label numbering
// where mapping knows them: Conformers recounted (ConformersMapped), and ResidueRows numbered the
// same way.
func (index CoordinateIndex) Mapped(mapping ResidueMapping) CoordinateIndex {
	index.Conformers = index.ConformersMapped(mapping)
	index.mapping = &mapping
	return index
}

const (
	noGroupIndexWarning         = "the coordinates have no group_PDB column: only rows with a label_seq_id were counted as polymer residues"
	unexpectedGroupRowsWarning  = "%d coordinate rows have a group_PDB value other than ATOM or HETATM: they were skipped"
	skippedRowsWarning          = "%d coordinate rows were skipped: a chain, residue or compound field is not plain text of at most %d bytes"
	skippedSequenceRowsWarning  = "%d _entity_poly_seq rows were skipped: an entity or position is not plain text of at most %d bytes"
	skippedPolymerRowsWarning   = "%d _entity_poly rows were skipped: an entity or type is not plain text of at most %d bytes"
	noPolymerWarning            = "the first model has no polymer residues"
	cutOffFileError             = "the %s loop ended inside a row: the file is cut off"
	tooManyResiduesError        = "more than %d polymer residues in the first model"
	tooManyPolymerEntityError   = "more than %d _entity_poly entities"
	tooManyPendingAtomError     = "more than %d HETATM records wait to be sorted into or out of their chain"
	tooManyLettersWarning       = "%d alternate location letters were left out of conformer counts: a residue has more than %d"
	skippedConformerRowsWarning = "%d coordinate rows were left out of conformer counts: a label, altloc, atom or element field is not plain text of at most %d bytes"
	tooManyRMSFAtomsWarning     = "the residue rows carry no rmsf: the first member has more than %d heavy atoms"
)

// ErrCoordinateIndexLimit marks a file over one of ReadCoordinateIndex's memory limits: reading it
// again gives the same result.
var ErrCoordinateIndexLimit = errors.New("coordinate index limit")

// ReadOption adds to what ReadCoordinateIndex keeps.
type ReadOption func(*readSettings)

type readSettings struct {
	memberReport bool
}

// WithMemberReport keeps, for a file with several model frames, each residue's sums per frame, for
// the member report (ResidueRows.MemberRows). They cost about 120 bytes per residue and frame, up to
// maxResidueMembers, so a read keeps them only when a report is written; without it the rows are
// the same and there is no report.
func WithMemberReport() ReadOption {
	return func(settings *readSettings) {
		settings.memberReport = true
	}
}

// ReadCoordinateIndex reads the polymer chains of a structure file's first model in one streamed
// pass.
//
// Polymer residues are mmCIF ATOM rows, and HETATM rows with a label_seq_id (MSE, SEP); an ATOM
// row counts without a label_seq_id (phenix writes "?" for some DNA chains). In a PDB-format file
// they are ATOM records, and HETATM residues between ATOM residues of their chain or named in its
// SEQRES before its TER record. Water never counts.
//
// A chain is a protein chain when its entity's _entity_poly.type is polypeptide(L) or
// polypeptide(D); when the file states no type for it, when more than half of its modeled residues
// have a peptide CCD type.
//
// The pass hands every polymer-residue atom of every model to its accumulators; the chains are
// the first one's. Memory is bounded by the read buffer and the residues of the first model,
// never by the file. It fails when the stream cannot be read, ctx is done first, the coordinates
// end inside a row, or the file is over a limit (ErrCoordinateIndexLimit).
func ReadCoordinateIndex(ctx context.Context, source io.Reader, format StructureFormat, options ...ReadOption) (CoordinateIndex, error) {
	var settings readSettings
	for _, option := range options {
		option(&settings)
	}
	reference, err := DefaultReference()
	if err != nil {
		return CoordinateIndex{}, fmt.Errorf("load reference list: %w", err)
	}
	chains := newChainAccumulator()
	conformers := newConformerAccumulator()
	conformers.keepMembers = settings.memberReport
	rmsfAccumulator := newRMSFAccumulator()
	sinks := []polymerAtomSink{chains, conformers, rmsfAccumulator}
	var read fileFacts
	switch format {
	case FormatMMCIF:
		read, err = readIndexMMCIF(ctx, source, sinks)
	case FormatPDB:
		read, err = readIndexPDB(ctx, source, sinks)
	default:
		return CoordinateIndex{}, fmt.Errorf("unknown structure format %d", format)
	}
	if err != nil {
		return CoordinateIndex{}, err
	}
	if chains.overflow || conformers.overflow {
		return CoordinateIndex{}, fmt.Errorf(tooManyResiduesError+": %w", maxIndexedResidues, ErrCoordinateIndexLimit)
	}
	index := CoordinateIndex{
		Chains:              chains.indexedChains(read, reference),
		Conformers:          conformers.counts(read.multipleModelFrames, nil),
		Members:             fileMembers(read.modelFrames, read.droppedFirstModelRows, conformers),
		Warnings:            read.warnings,
		conformerTally:      conformers,
		multipleModelFrames: read.multipleModelFrames,
	}
	rmsf, rmsfWarning, err := rmsfAccumulator.residueValues(index.Members)
	if err != nil {
		return CoordinateIndex{}, fmt.Errorf("compute the residues' rmsf: %w", err)
	}
	index.rmsf = rmsf
	if rmsfWarning != "" {
		index.Warnings = append(index.Warnings, rmsfWarning)
	}
	if conformers.skipped > 0 {
		index.Warnings = append(index.Warnings, fmt.Sprintf(skippedConformerRowsWarning, conformers.skipped, maxCopyFieldBytes))
	}
	if conformers.lettersDropped > 0 {
		index.Warnings = append(index.Warnings, fmt.Sprintf(tooManyLettersWarning, conformers.lettersDropped, maxAltPositionsPerResidue))
	}
	if len(index.Chains) == 0 {
		index.Warnings = append(index.Warnings, noPolymerWarning)
	}
	return index, nil
}

// polymerAtom is one coordinate row of a polymer residue. Each accumulator takes what it needs.
type polymerAtom struct {
	// firstModel is set for the rows of the file's first model.
	firstModel bool
	// frame counts the model frames read before the row's own: 0 in the first. A frame is a run of
	// rows of one model, so a model the file returns to counts as a new frame.
	frame int
	// model is the model number the file gives the row (mmCIF pdbx_PDB_model_num, the PDB MODEL
	// record's serial), empty when it gives none.
	model string
	// chain is the author chain.
	chain     string
	entityID  string
	authSeqID string
	// authSeqFromLabel is set when an mmCIF row has no auth_seq_id and authSeqID holds its
	// label_seq_id instead: enough to index the row, but not author numbering the file gives.
	authSeqFromLabel bool
	insCode          string
	compound         string
	// labelAsymID and labelSeqID are the mmCIF label chain and residue number; empty in PDB
	// format, and labelSeqID where the file writes none.
	labelAsymID string
	labelSeqID  string
	// altID is the alternate location letter, empty for none.
	altID    string
	atomName string
	// element is upper case, empty when the file gives none.
	element string
	// occupancy is the raw value; parseOccupancy reads it.
	occupancy string
	// bIso is the raw isotropic B-factor (mmCIF B_iso_or_equiv, PDB columns 61-66), empty when the
	// file gives none; residue rows read it (parseOptionalNumber).
	bIso string
	// x, y and z are the raw Cartesian coordinates in Å (mmCIF Cartn_x/y/z, PDB columns 31-54),
	// empty when the file gives none; the residue RMSF reads them (parsePosition).
	x, y, z string
}

// polymerAtomSink takes the polymer-residue atoms of one read. The strings of an atom may share
// memory with the line they were read from, so a sink clones what it keeps.
type polymerAtomSink interface {
	addAtom(atom polymerAtom)
}

// fileFacts is what a read learned besides the atoms: the polymer types and deposited lengths the
// file states, and its warnings.
type fileFacts struct {
	// entityTypes holds the _entity_poly.type of each entity, lower case.
	entityTypes map[string]string
	// entityLengths counts the distinct _entity_poly_seq positions of each entity.
	entityLengths map[string]int
	// seqresLengths counts the SEQRES residue names of each chain.
	seqresLengths map[string]int
	// multipleModelFrames is set when coordinate rows of a model after the first were read,
	// whatever they hold (polymer, ligands or water).
	multipleModelFrames bool
	// modelFrames counts the model frames with a coordinate row of any kind, 0 when the file has
	// no coordinate rows.
	modelFrames int
	// droppedFirstModelRows counts the first model's coordinate rows left out of the polymer
	// atoms because a chain, residue or compound field is not plain text (fileMembers).
	droppedFirstModelRows int
	warnings              []string
}

// residuePosition is one residue of a chain: author residue number and insertion code.
type residuePosition struct {
	authSeqID string
	insCode   string
}

// residueFacts is what the first atom read at a position says about its residue.
type residueFacts struct {
	compound string
	entityID string
}

// chainAccumulator keeps the residues of each author chain of the first model.
type chainAccumulator struct {
	chains   map[string]map[residuePosition]residueFacts
	residues int
	// overflow is set once the residues ran past maxIndexedResidues or the chains past
	// maxDistinctChains.
	overflow bool
}

func newChainAccumulator() *chainAccumulator {
	return &chainAccumulator{chains: map[string]map[residuePosition]residueFacts{}}
}

func (a *chainAccumulator) addAtom(atom polymerAtom) {
	if !atom.firstModel || a.overflow {
		return
	}
	positions, seen := a.chains[atom.chain]
	if !seen {
		if len(a.chains) >= maxDistinctChains {
			a.overflow = true
			return
		}
		positions = map[residuePosition]residueFacts{}
		a.chains[strings.Clone(atom.chain)] = positions
	}
	position := residuePosition{authSeqID: atom.authSeqID, insCode: atom.insCode}
	if _, seen := positions[position]; seen {
		return
	}
	if a.residues >= maxIndexedResidues {
		a.overflow = true
		return
	}
	position = residuePosition{authSeqID: strings.Clone(atom.authSeqID), insCode: strings.Clone(atom.insCode)}
	positions[position] = residueFacts{compound: strings.Clone(atom.compound), entityID: strings.Clone(atom.entityID)}
	a.residues++
}

// indexedChains turns the kept residues into chain rows, in chain order.
func (a *chainAccumulator) indexedChains(read fileFacts, reference *Reference) []IndexedChain {
	chainIDs := slices.Sorted(maps.Keys(a.chains))
	chains := make([]IndexedChain, 0, len(chainIDs))
	for _, chainID := range chainIDs {
		positions := a.chains[chainID]
		peptides := 0
		entityCounts := map[string]int{}
		for _, facts := range positions {
			if category, known := reference.ccdCategoryOf(facts.compound); known && category == CCDPeptide {
				peptides++
			}
			if facts.entityID != "" {
				entityCounts[facts.entityID]++
			}
		}
		chain := IndexedChain{
			AuthAsymID:      chainID,
			EntityID:        mostCommon(entityCounts),
			ModeledResidues: len(positions),
			Protein:         peptides*2 > len(positions),
			ProteinSource:   ProteinFromResidueMajority,
		}
		if polymerType := read.entityTypes[chain.EntityID]; chain.EntityID != "" && polymerType != "" {
			chain.Protein = proteinPolymerTypes[polymerType]
			chain.ProteinSource = ProteinFromEntityPolyType
		}
		switch {
		case chain.EntityID != "" && read.entityLengths[chain.EntityID] > 0:
			chain.DepositedLength = read.entityLengths[chain.EntityID]
			chain.LengthSource = LengthFromEntityPolySeq
		case read.seqresLengths[chainID] > 0:
			chain.DepositedLength = read.seqresLengths[chainID]
			chain.LengthSource = LengthFromSeqres
		}
		chains = append(chains, chain)
	}
	return chains
}

// mostCommon returns the key with the highest count, the smallest key on a tie; empty for no keys.
func mostCommon(counts map[string]int) string {
	best := ""
	for _, key := range slices.Sorted(maps.Keys(counts)) {
		if best == "" || counts[key] > counts[best] {
			best = key
		}
	}
	return best
}

// coordinateIndexCategories are the mmCIF categories ReadCoordinateIndex streams.
var coordinateIndexCategories = []string{"_atom_site", "_entity_poly", "_entity_poly_seq"}

// indexAtomSite turns _atom_site rows into polymer-residue atoms as they are read.
type indexAtomSite struct {
	columns struct {
		group, labelCompound, authCompound, authAsymID, labelAsymID, authSeqID, labelSeqID, insCode, entityID, model int
		altID, labelAtom, authAtom, element, occupancy, bIso, x, y, z                                                int
	}
	sinks []polymerAtomSink
	// firstModel is the pdbx_PDB_model_num of the first row; laterModel is set once a row of
	// another model was read, whatever it holds.
	firstModel string
	modelSeen  bool
	laterModel bool
	// lastModel is the pdbx_PDB_model_num of the last row; frame counts the times it changed, so
	// each run of rows of one model is a frame (frames), and it is the polymerAtom frame of the
	// current run of rows.
	lastModel     string
	frame         int
	unknownGroups int
	skipped       int
	// noGroupColumn is set when the loop has no group_PDB column.
	noGroupColumn bool
}

func newIndexAtomSite(columns []string, sinks []polymerAtomSink) *indexAtomSite {
	site := &indexAtomSite{sinks: sinks}
	site.columns.group = slices.Index(columns, "group_pdb")
	site.columns.labelCompound = slices.Index(columns, "label_comp_id")
	site.columns.authCompound = slices.Index(columns, "auth_comp_id")
	site.columns.authAsymID = slices.Index(columns, "auth_asym_id")
	site.columns.labelAsymID = slices.Index(columns, "label_asym_id")
	site.columns.authSeqID = slices.Index(columns, "auth_seq_id")
	site.columns.labelSeqID = slices.Index(columns, "label_seq_id")
	site.columns.insCode = slices.Index(columns, "pdbx_pdb_ins_code")
	site.columns.entityID = slices.Index(columns, "label_entity_id")
	site.columns.model = slices.Index(columns, "pdbx_pdb_model_num")
	site.columns.altID = slices.Index(columns, "label_alt_id")
	site.columns.labelAtom = slices.Index(columns, "label_atom_id")
	site.columns.authAtom = slices.Index(columns, "auth_atom_id")
	site.columns.element = slices.Index(columns, "type_symbol")
	site.columns.occupancy = slices.Index(columns, "occupancy")
	site.columns.bIso = slices.Index(columns, "b_iso_or_equiv")
	site.columns.x = slices.Index(columns, "cartn_x")
	site.columns.y = slices.Index(columns, "cartn_y")
	site.columns.z = slices.Index(columns, "cartn_z")
	site.noGroupColumn = site.columns.group < 0
	return site
}

// frames counts the model frames of the rows read so far: runs of rows of one model.
func (s *indexAtomSite) frames() int {
	if !s.modelSeen {
		return 0
	}
	return s.frame + 1
}

func (s *indexAtomSite) add(row []string) {
	// The first model is the one of the file's first coordinate row, whatever that row holds: a
	// first model of ligands and water only has no chains.
	model := cell(row, s.columns.model)
	if !s.modelSeen {
		s.firstModel = strings.Clone(model)
		s.lastModel = s.firstModel
		s.modelSeen = true
	}
	if model != s.firstModel {
		s.laterModel = true
	}
	if model != s.lastModel {
		s.lastModel = strings.Clone(model)
		s.frame++
	}
	labelSeqID := cell(row, s.columns.labelSeqID)
	if !s.isPolymerRow(row, labelSeqID != "") {
		return
	}
	compound := strings.ToUpper(firstNonEmpty(cell(row, s.columns.labelCompound), cell(row, s.columns.authCompound)))
	if compound == "" || isWater(compound) {
		return
	}
	authSeqID := cell(row, s.columns.authSeqID)
	atom := polymerAtom{
		firstModel:       model == s.firstModel,
		frame:            s.frame,
		model:            model,
		chain:            firstNonEmpty(cell(row, s.columns.authAsymID), cell(row, s.columns.labelAsymID)),
		entityID:         cell(row, s.columns.entityID),
		authSeqID:        firstNonEmpty(authSeqID, labelSeqID),
		authSeqFromLabel: authSeqID == "",
		insCode:          cell(row, s.columns.insCode),
		compound:         compound,

		labelAsymID: cell(row, s.columns.labelAsymID),
		labelSeqID:  labelSeqID,
		altID:       cell(row, s.columns.altID),
		atomName:    firstNonEmpty(cell(row, s.columns.labelAtom), cell(row, s.columns.authAtom)),
		element:     strings.ToUpper(cell(row, s.columns.element)),
		occupancy:   cell(row, s.columns.occupancy),
		bIso:        cell(row, s.columns.bIso),
		x:           cell(row, s.columns.x),
		y:           cell(row, s.columns.y),
		z:           cell(row, s.columns.z),
	}
	if atom.chain == "" || atom.authSeqID == "" ||
		!plainCopyText(atom.chain, atom.entityID, atom.authSeqID, atom.insCode, atom.compound) {
		s.skipped++
		return
	}
	for _, sink := range s.sinks {
		sink.addAtom(atom)
	}
}

// isPolymerRow applies the polymer-residue rule to a row's group: ATOM rows count, HETATM rows
// only with a label_seq_id. Without a group_PDB column, only rows with a label_seq_id count.
func (s *indexAtomSite) isPolymerRow(row []string, hasLabelSeqID bool) bool {
	if s.noGroupColumn {
		return hasLabelSeqID
	}
	group := strings.ToUpper(cell(row, s.columns.group))
	switch group {
	case "ATOM":
		return true
	case "HETATM":
		return hasLabelSeqID
	default:
		s.unknownGroups++
		return false
	}
}

// entityPolySink keeps the polymer type of each entity: the first _entity_poly row of an entity
// with a type.
type entityPolySink struct {
	columns struct{ entityID, polymerType int }
	types   map[string]string
	// skipped counts the rows whose entity or type is not plain text of at most
	// maxCopyFieldBytes; overflow is set once the entities ran past maxDistinctChains.
	skipped  int
	overflow bool
}

func newEntityPolySink(columns []string) *entityPolySink {
	sink := &entityPolySink{types: map[string]string{}}
	sink.columns.entityID = slices.Index(columns, "entity_id")
	sink.columns.polymerType = slices.Index(columns, "type")
	return sink
}

func (s *entityPolySink) add(row []string) {
	entityID := cell(row, s.columns.entityID)
	polymerType := cell(row, s.columns.polymerType)
	if entityID == "" || polymerType == "" || s.overflow {
		return
	}
	if !plainCopyText(entityID, polymerType) {
		s.skipped++
		return
	}
	if _, seen := s.types[entityID]; seen {
		return
	}
	if len(s.types) >= maxDistinctChains {
		s.overflow = true
		return
	}
	s.types[strings.Clone(entityID)] = strings.ToLower(polymerType)
}

// entityPolySeqSink counts the distinct positions of each entity's sequence.
type entityPolySeqSink struct {
	columns struct{ entityID, num int }
	numbers map[string]map[string]struct{}
	kept    int
	// skipped counts the rows whose entity or number is not plain text of at most
	// maxCopyFieldBytes; overflow is set once the positions ran past maxSequencePositions.
	skipped  int
	overflow bool
}

func newEntityPolySeqSink(columns []string) *entityPolySeqSink {
	sink := &entityPolySeqSink{numbers: map[string]map[string]struct{}{}}
	sink.columns.entityID = slices.Index(columns, "entity_id")
	sink.columns.num = slices.Index(columns, "num")
	return sink
}

func (s *entityPolySeqSink) add(row []string) {
	entityID := cell(row, s.columns.entityID)
	number := cell(row, s.columns.num)
	if entityID == "" || number == "" || s.overflow {
		return
	}
	if !plainCopyText(entityID, number) {
		s.skipped++
		return
	}
	numbers, seen := s.numbers[entityID]
	if !seen {
		numbers = map[string]struct{}{}
		s.numbers[strings.Clone(entityID)] = numbers
	}
	if _, seen := numbers[number]; seen {
		return
	}
	if s.kept >= maxSequencePositions {
		s.overflow = true
		return
	}
	numbers[strings.Clone(number)] = struct{}{}
	s.kept++
}

func (s *entityPolySeqSink) lengths() map[string]int {
	lengths := make(map[string]int, len(s.numbers))
	for entityID, numbers := range s.numbers {
		lengths[entityID] = len(numbers)
	}
	return lengths
}

// indexCategories collects the streamed categories of one mmCIF read, so a category written in
// pair form (one row, no loop) can be told apart and fed afterwards.
type indexCategories struct {
	atoms    []polymerAtomSink
	atomSite *indexAtomSite
	polymer  *entityPolySink
	sequence *entityPolySeqSink
	started  map[string]bool
}

func (c *indexCategories) sinks() map[string]func(columns []string) rowSink {
	return map[string]func(columns []string) rowSink{
		"_atom_site": func(columns []string) rowSink {
			c.started["_atom_site"] = true
			c.atomSite = newIndexAtomSite(columns, c.atoms)
			return c.atomSite
		},
		"_entity_poly": func(columns []string) rowSink {
			c.started["_entity_poly"] = true
			c.polymer = newEntityPolySink(columns)
			return c.polymer
		},
		"_entity_poly_seq": func(columns []string) rowSink {
			c.started["_entity_poly_seq"] = true
			c.sequence = newEntityPolySeqSink(columns)
			return c.sequence
		},
	}
}

// feedPairForm feeds a category written as pairs (a single row) to its sink; a looped category
// was fed while it was read.
func (c *indexCategories) feedPairForm(document *Document, sinks map[string]func(columns []string) rowSink) {
	for _, category := range coordinateIndexCategories {
		table := document.Table(category)
		if c.started[category] || table == nil {
			continue
		}
		sink := sinks[category](table.Columns)
		for _, row := range table.Rows {
			sink.add(row)
		}
	}
}

func readIndexMMCIF(ctx context.Context, source io.Reader, atoms []polymerAtomSink) (fileFacts, error) {
	categories := &indexCategories{atoms: atoms, started: map[string]bool{}}
	sinks := categories.sinks()
	document, err := parseStream(ctx, source, parseOptions{
		onlyTables:      map[string]struct{}{},
		rowSinks:        sinks,
		keptValueBudget: maxKeptValueBytes,
	})
	if err != nil {
		return fileFacts{}, fmt.Errorf("read mmCIF: %w", err)
	}
	for _, category := range coordinateIndexCategories {
		if table := document.Table(category); table != nil && !table.Complete {
			return fileFacts{}, fmt.Errorf(cutOffFileError, category)
		}
	}
	categories.feedPairForm(document, sinks)
	read := fileFacts{entityTypes: map[string]string{}, entityLengths: map[string]int{}, warnings: []string{}}
	for _, note := range document.notes.messages {
		read.warnings = append(read.warnings, "parser limit: "+note)
	}
	if polymer := categories.polymer; polymer != nil {
		if polymer.overflow {
			return fileFacts{}, fmt.Errorf(tooManyPolymerEntityError+": %w", maxDistinctChains, ErrCoordinateIndexLimit)
		}
		read.entityTypes = polymer.types
		if polymer.skipped > 0 {
			read.warnings = append(read.warnings, fmt.Sprintf(skippedPolymerRowsWarning, polymer.skipped, maxCopyFieldBytes))
		}
	}
	if sequence := categories.sequence; sequence != nil {
		if sequence.overflow {
			return fileFacts{}, fmt.Errorf("more than %d _entity_poly_seq positions: %w", maxSequencePositions, ErrCoordinateIndexLimit)
		}
		read.entityLengths = sequence.lengths()
		if sequence.skipped > 0 {
			read.warnings = append(read.warnings, fmt.Sprintf(skippedSequenceRowsWarning, sequence.skipped, maxCopyFieldBytes))
		}
	}
	if site := categories.atomSite; site != nil {
		read.multipleModelFrames = site.laterModel
		read.modelFrames = site.frames()
		// With one frame every row is the first model's, and with more the count is not used.
		read.droppedFirstModelRows = site.skipped
		if site.noGroupColumn {
			read.warnings = append(read.warnings, noGroupIndexWarning)
		}
		if site.unknownGroups > 0 {
			read.warnings = append(read.warnings, fmt.Sprintf(unexpectedGroupRowsWarning, site.unknownGroups))
		}
		if site.skipped > 0 {
			read.warnings = append(read.warnings, fmt.Sprintf(skippedRowsWarning, site.skipped, maxCopyFieldBytes))
		}
	}
	return read, nil
}

// pendingAtom is a HETATM record of a PDB-format file waiting to be sorted into or out of its
// chain: its line, read again when it is sorted in (pdbIndexReader.atomOf), which takes less memory
// than its fields. afterAtom is set when an ATOM record of the chain came before it in the model.
type pendingAtom struct {
	line      string
	afterAtom bool
}

// pdbIndexReader applies the polymer-residue rule to the records of a PDB-format file, one model
// at a time.
type pdbIndexReader struct {
	sinks []polymerAtomSink
	// seqresNames holds the residue names of each chain's SEQRES records; seqresLengths counts
	// them.
	seqresNames   map[string]map[string]bool
	seqresLengths map[string]int
	nameCount     int
	notes         *limitNotes
	// frames counts the models before the current one that have a coordinate record; its open
	// is set once the current one has one. Its count is the polymerAtom frame of the current model.
	frames pdbModelFrames
	// model is the serial of the current model's MODEL record, empty when it has none.
	model string
	// Per model: the chains with an ATOM record so far, the chains past their TER record, the
	// HETATM records waiting for their chain's next ATOM record or its end, and the chain of the
	// last coordinate record (for a TER record that names none).
	chainHasAtoms map[string]bool
	terminated    map[string]bool
	pending       map[string][]pendingAtom
	pendingCount  int
	lastChain     string
	// skipped counts the coordinate records left out because a chain, residue or compound field
	// is not plain text; firstModelSkipped those of them in the first model.
	skipped           int
	firstModelSkipped int
	overflow          bool
}

func newPDBIndexReader(sinks []polymerAtomSink, notes *limitNotes) *pdbIndexReader {
	reader := &pdbIndexReader{
		sinks:         sinks,
		seqresNames:   map[string]map[string]bool{},
		seqresLengths: map[string]int{},
		notes:         notes,
	}
	reader.startModel()
	return reader
}

func (r *pdbIndexReader) startModel() {
	r.chainHasAtoms = map[string]bool{}
	r.terminated = map[string]bool{}
	r.pending = map[string][]pendingAtom{}
	r.pendingCount = 0
	r.lastChain = ""
}

// addSeqres reads a SEQRES record: the chain and the residue names in columns 20 to 70.
func (r *pdbIndexReader) addSeqres(line string) {
	chain := slice(line, 11, 12)
	for name := range strings.FieldsSeq(slice(line, 19, 70)) {
		r.seqresLengths[chain]++
		name = strings.ToUpper(name)
		names := r.seqresNames[chain]
		if names[name] {
			continue
		}
		if r.nameCount >= maxSequenceNames {
			r.notes.add("more than %d distinct SEQRES residue names: the rest were ignored, so a HETATM residue after its chain's last ATOM record may be left out", maxSequenceNames)
			continue
		}
		if names == nil {
			names = map[string]bool{}
			r.seqresNames[chain] = names
		}
		names[name] = true
		r.nameCount++
	}
}

// endModel sorts the records still waiting at the end of a model, as at a TER record.
func (r *pdbIndexReader) endModel() {
	for _, chain := range slices.Sorted(maps.Keys(r.pending)) {
		r.resolve(chain, false)
	}
	r.model = ""
	r.startModel()
}

// addTer ends a chain's polymer block: its waiting HETATM residues count only when its SEQRES
// names them, and its later HETATM records do not count.
func (r *pdbIndexReader) addTer(line string) {
	chain := slice(line, 21, 22)
	if chain == "" {
		chain = r.lastChain
	}
	r.resolve(chain, false)
	r.terminated[chain] = true
}

// atomOf reads the fields of an ATOM or HETATM record of the current model. line is a string of
// its own (readIndexPDB copies each line), so the fields may share its memory.
func (r *pdbIndexReader) atomOf(line string) polymerAtom {
	return polymerAtom{
		firstModel: r.frames.count == 0,
		frame:      r.frames.count,
		model:      r.model,
		chain:      slice(line, 21, 22),
		authSeqID:  slice(line, 22, 26),
		insCode:    slice(line, 26, 27),
		compound:   upperSlice(line, 17, 20),

		altID:     slice(line, 16, 17),
		atomName:  slice(line, 12, 16),
		element:   upperSlice(line, 76, 78),
		occupancy: slice(line, 54, 60),
		bIso:      slice(line, 60, 66),
		x:         slice(line, 30, 38),
		y:         slice(line, 38, 46),
		z:         slice(line, 46, 54),
	}
}

// addCoordinate reads an ATOM or HETATM record of the current model.
func (r *pdbIndexReader) addCoordinate(record string, line string) {
	r.frames.coordinate()
	atom := r.atomOf(line)
	compound := atom.compound
	r.lastChain = atom.chain
	if compound == "" || isWater(compound) {
		return
	}
	if atom.authSeqID == "" || !plainCopyText(atom.chain, atom.authSeqID, atom.insCode, atom.compound) {
		r.skipped++
		if atom.firstModel {
			r.firstModelSkipped++
		}
		return
	}
	switch record {
	case "ATOM":
		delete(r.terminated, atom.chain)
		r.resolve(atom.chain, true)
		r.chainHasAtoms[atom.chain] = true
		r.emit(atom)
	case "HETATM":
		if r.terminated[atom.chain] {
			return
		}
		if r.pendingCount >= maxPendingAtoms {
			r.overflow = true
			return
		}
		r.pending[atom.chain] = append(r.pending[atom.chain], pendingAtom{line: line, afterAtom: r.chainHasAtoms[atom.chain]})
		r.pendingCount++
	default:
		panic(fmt.Sprintf("pdbIndexReader.addCoordinate called with record %q", record))
	}
}

// resolve sorts a chain's waiting HETATM records. Before an ATOM record of the chain
// (byAtom), a record that followed another ATOM record of the chain sits between ATOM residues
// and counts; otherwise a record counts only when the chain's SEQRES names its residue.
func (r *pdbIndexReader) resolve(chain string, byAtom bool) {
	waiting := r.pending[chain]
	if len(waiting) == 0 {
		return
	}
	names := r.seqresNames[chain]
	for _, held := range waiting {
		atom := r.atomOf(held.line)
		if (byAtom && held.afterAtom) || names[atom.compound] {
			r.emit(atom)
		}
	}
	r.pendingCount -= len(waiting)
	delete(r.pending, chain)
}

func (r *pdbIndexReader) emit(atom polymerAtom) {
	for _, sink := range r.sinks {
		sink.addAtom(atom)
	}
}

func readIndexPDB(ctx context.Context, source io.Reader, atoms []polymerAtomSink) (fileFacts, error) {
	lines := newLineReader(ctx, source)
	notes := limitNotes{}
	reader := newPDBIndexReader(atoms, &notes)
	for {
		raw, _, ok := lines.next()
		if !ok {
			break
		}
		line := string(raw)
		record := recordName(line)
		switch record {
		case "SEQRES":
			reader.addSeqres(line)
		case "MODEL":
			reader.endModel()
			reader.frames.model()
			// The serial, columns 11 to 14 (after endModel, which clears it).
			reader.model = slice(line, 10, 14)
		case "ENDMDL":
			reader.endModel()
			reader.frames.endModel()
		case "TER":
			reader.addTer(line)
		case "ATOM", "HETATM":
			reader.addCoordinate(record, line)
		default:
			// Every other record carries nothing the index needs.
		}
		if reader.overflow {
			return fileFacts{}, fmt.Errorf(tooManyPendingAtomError+": %w", maxPendingAtoms, ErrCoordinateIndexLimit)
		}
	}
	if err := lines.stopErr(); err != nil {
		return fileFacts{}, fmt.Errorf("read PDB file: %w", err)
	}
	reader.endModel()
	reader.frames.end()
	read := fileFacts{
		entityTypes:   map[string]string{},
		entityLengths: map[string]int{},
		seqresLengths: reader.seqresLengths,
		// frames counts the models with a coordinate record of any kind.
		multipleModelFrames:   reader.frames.count > 1,
		modelFrames:           reader.frames.count,
		droppedFirstModelRows: reader.firstModelSkipped,
		warnings:              []string{},
	}
	for _, note := range notes.messages {
		read.warnings = append(read.warnings, "parser limit: "+note)
	}
	if reader.skipped > 0 {
		read.warnings = append(read.warnings, fmt.Sprintf(skippedRowsWarning, reader.skipped, maxCopyFieldBytes))
	}
	return read, nil
}
