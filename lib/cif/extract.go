package cif

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// Extract derives the registry values from a parsed mmCIF document using the
// embedded cofactor reference list.
func Extract(document *Document) (Result, error) {
	reference, err := DefaultReference()
	if err != nil {
		return Result{}, fmt.Errorf("load reference list: %w", err)
	}
	return ExtractWithReference(document, reference)
}

// extractionTables are the categories Extract reads besides _atom_site.
var extractionTables = map[string]struct{}{
	"_struct_conn":                   {},
	"_struct_ref_seq_dif":            {},
	"_pdbx_entity_nonpoly":           {},
	"_entity":                        {},
	"_struct_ref":                    {},
	"_struct_ref_seq":                {},
	"_software":                      {},
	"_chem_comp":                     {},
	"_pdbx_entity_branch_descriptor": {},
	"_pdbx_entity_branch_list":       {},
	"_pdbx_entity_instance_feature":  {},
	"_pdbx_struct_mod_residue":       {},
	"_ihm_ligand_probe":              {},
	"_ihm_model_list":                {},
	// The depositors' names (header.go); a loop when there is more than one.
	"_audit_author": {},
}

// ExtractText parses text and extracts its values in a single pass. The
// coordinate loop and _struct_conn are reduced to counts and metal partners
// while they are read and the rows of categories Extract does not use are
// skipped, so memory stays far below Parse followed by Extract and does not
// grow with the file's content (see limits.go). Result.Connections is empty;
// use Parse and Extract when the connections themselves are needed. The returned document holds the scalar items and
// the small tables only. Set truncated for the head of a larger file.
//
// The read stops after TimeBudget, or when ctx is done if that comes first; the
// result then carries the warning "parser limit: time budget exceeded ..." and
// the atom counts are left out, as for a cut-off read.
func ExtractText(text string, truncated bool) (*Document, Result, error) {
	ctx, cancel := withTimeBudget(context.Background())
	defer cancel()
	return ExtractTextContext(ctx, text, truncated)
}

// ExtractTextContext is ExtractText bounded by ctx only: the caller sets the
// deadline.
func ExtractTextContext(ctx context.Context, text string, truncated bool) (*Document, Result, error) {
	reference, err := DefaultReference()
	if err != nil {
		return nil, Result{}, fmt.Errorf("load reference list: %w", err)
	}
	return extractText(ctx, text, truncated, reference)
}

// ExtractTextWithReference is ExtractText with an explicit reference list.
func ExtractTextWithReference(text string, truncated bool, reference *Reference) (*Document, Result, error) {
	ctx, cancel := withTimeBudget(context.Background())
	defer cancel()
	return extractText(ctx, text, truncated, reference)
}

func extractText(ctx context.Context, text string, truncated bool, reference *Reference) (*Document, Result, error) {
	document := parse(ctx, text, truncated, parseOptions{streamAtomSite: true, streamStructConn: true, onlyTables: extractionTables})
	result, err := ExtractWithReference(document, reference)
	if err != nil {
		return nil, Result{}, fmt.Errorf("extract mmCIF values: %w", err)
	}
	return document, result, nil
}

// ExtractWithReference is Extract with an explicit reference list.
func ExtractWithReference(document *Document, reference *Reference) (Result, error) {
	result := Result{
		Ligands:          []Compound{},
		Cofactors:        []Compound{},
		Glycans:          []Glycan{},
		ReferenceVersion: reference.Version,
		Warnings:         []string{},
	}
	if !reference.Approved {
		result.Warnings = append(result.Warnings, DraftWarning)
	}
	var links metalLinks
	if document.metalLinks != nil {
		links = document.metalLinks.links
		if links.overflow {
			result.Warnings = append(result.Warnings, fmt.Sprintf("more than %d distinct metalc connections: the rest were ignored, so a metal ion may be classified without its link", maxMetalLinks))
		}
	} else {
		result.Connections = readConnections(document)
		links = metalLinksFromConnections(result.Connections)
	}
	result.SequenceDifferences = readSequenceDifferences(document)
	result.Mutations = readMutations(document, result.SequenceDifferences)
	result.Program = mmcifProgram(document)
	result.Header = readHeader(document)

	atoms, instances, warning := readAtomSite(document)
	result.Atoms = atoms
	if warning != "" {
		result.Warnings = append(result.Warnings, warning)
		result.AtomsCutOff = true
	}
	if table := document.Table("_pdbx_entity_nonpoly"); table != nil {
		for _, row := range table.Rows {
			if id := strings.ToUpper(table.Value(row, "comp_id")); id != "" {
				instances[compoundInstance{compoundID: id}] = instanceFacts{entityID: table.Value(row, "entity_id")}
			}
		}
	}

	for _, note := range document.notes.messages {
		result.Warnings = append(result.Warnings, "parser limit: "+note)
	}

	annotations := readAnnotations(document, atomSiteHasIHMModels(document))
	result.Warnings = append(result.Warnings, annotations.warnings...)
	if !annotations.entitiesRead {
		// Without _entity, nothing says which residues the chains hold.
		for instance, facts := range instances {
			facts.chainsUndeclared = true
			instances[instance] = facts
		}
	}
	sorted, err := classifyCompounds(instances, links, annotations, reference)
	if err != nil {
		return Result{}, fmt.Errorf("classify compounds: %w", err)
	}
	result.Warnings = append(result.Warnings, sorted.warnings...)
	if sorted.tooMany {
		result.Warnings = append(result.Warnings, tooManyCompoundsWarning)
	}
	result.Ligands = sorted.ligands
	result.Cofactors = sorted.cofactors
	result.CompoundSources = sorted.sources
	if annotations.glycans != nil {
		result.Glycans = annotations.glycans
	}
	return result, nil
}

// compoundInstance is one placed copy of a non-polymer compound. Instances read
// from _pdbx_entity_nonpoly alone have no location and carry only the compound
// ID. The maps of instances hold what the coordinates say about each instance
// (instanceFacts): its distinct atoms and the element of its first atom.
type compoundInstance struct {
	compoundID string
	asymID     string
	authSeqID  string
	insCode    string
}

// located is false for an instance read from _pdbx_entity_nonpoly alone. A
// PDB-format residue on a blank chain is located by its residue number.
func (instance compoundInstance) located() bool {
	return instance.asymID != "" || instance.authSeqID != ""
}

// linkKey is the key a metalc row records for one of its sides: the instance
// itself, or the bare compound ID when the row names no location for it, so
// the row applies to every instance of the compound.
func (instance compoundInstance) linkKey() compoundInstance {
	if instance.located() {
		return instance
	}
	return compoundInstance{compoundID: instance.compoundID}
}

func partnerInstance(partner Partner) compoundInstance {
	return compoundInstance{
		compoundID: strings.ToUpper(partner.LabelCompID),
		asymID:     partner.LabelAsymID,
		authSeqID:  partner.AuthSeqID,
		insCode:    partner.InsCode,
	}
}

type residueKey struct {
	chain   string
	seq     string
	insCode string
}

// atomSiteReader reduces _atom_site rows to counts as they arrive, so a large
// coordinate loop never has to be held in memory.
type atomSiteReader struct {
	columns atomSiteColumns
	tally   *coordinateTally
	// polymer feeds the polymer-residue atoms to conformers, as the coordinate index reads them:
	// altloc_fraction comes from the same counting as conformer_count.
	polymer    *indexAtomSite
	conformers *conformerAccumulator
	// started is set after the first row; firstModel is that row's model number.
	started    bool
	firstModel string
	lastModel  string
}

// atomSiteColumns holds the index of each column the reader uses, -1 when the
// loop does not have it.
type atomSiteColumns struct {
	model, group, compound, asymID, authSeqID, insCode, atomID, element int
	authAsymID, labelSeqID, altID, occupancy, entityID                  int
}

func newAtomSiteReader(columns []string) *atomSiteReader {
	conformers := newConformerAccumulator()
	index := func(name string) int {
		for position, candidate := range columns {
			if candidate == name {
				return position
			}
		}
		return -1
	}
	return &atomSiteReader{
		columns: atomSiteColumns{
			model:      index("pdbx_pdb_model_num"),
			group:      index("group_pdb"),
			compound:   index("label_comp_id"),
			asymID:     index("label_asym_id"),
			authSeqID:  index("auth_seq_id"),
			insCode:    index("pdbx_pdb_ins_code"),
			atomID:     index("label_atom_id"),
			element:    index("type_symbol"),
			authAsymID: index("auth_asym_id"),
			labelSeqID: index("label_seq_id"),
			altID:      index("label_alt_id"),
			occupancy:  index("occupancy"),
			entityID:   index("label_entity_id"),
		},
		tally:      newCoordinateTally(),
		polymer:    newIndexAtomSite(columns, []polymerAtomSink{conformers}),
		conformers: conformers,
	}
}

func cell(row []string, index int) string {
	if index < 0 || index >= len(row) {
		return ""
	}
	return cleanValue(row[index])
}

func (r *atomSiteReader) add(row []string) {
	r.polymer.add(row)
	columns := r.columns
	tally := r.tally
	model := cell(row, columns.model)
	if !r.started {
		r.started = true
		r.firstModel = model
		r.lastModel = model
		tally.modelCount = 1
	}
	if model != r.lastModel {
		r.lastModel = model
		tally.modelCount++
	}
	laterModel := model != r.firstModel
	group := strings.ToUpper(cell(row, columns.group))
	if group == "" {
		group = "ATOM"
	}
	compound := strings.ToUpper(cell(row, columns.compound))
	element := strings.ToUpper(cell(row, columns.element))
	if group == "HETATM" && compound != "" {
		tally.addHetero(compoundInstance{
			compoundID: compound,
			asymID:     cell(row, columns.asymID),
			authSeqID:  cell(row, columns.authSeqID),
			insCode:    cell(row, columns.insCode),
		}, heteroAtom{
			name:       cell(row, columns.atomID),
			element:    element,
			entityID:   cell(row, columns.entityID),
			inChain:    cell(row, columns.labelSeqID) != "",
			laterModel: laterModel,
		})
	}
	// Only the first model is counted; later models add compound instances
	// that an integrative (IHM) file lists too.
	if laterModel {
		return
	}
	if group == "HETATM" && isWater(compound) {
		return
	}
	if element == "H" || element == "D" {
		return
	}
	tally.atomCount++
	if group == "HETATM" {
		return
	}
	chain := firstNonEmpty(cell(row, columns.authAsymID), cell(row, columns.asymID))
	residue := residueKey{
		chain:   chain,
		seq:     firstNonEmpty(cell(row, columns.authSeqID), cell(row, columns.labelSeqID)),
		insCode: cell(row, columns.insCode),
	}
	tally.addResidue(chain, residue, cell(row, columns.altID), func() float64 {
		return parseOccupancy(cell(row, columns.occupancy))
	})
}

const (
	atomSiteCutOffWarning = "atom_site coordinates were cut off by the read limit: atom counts, residue counts and altloc fraction not extracted"
	atomSiteTimedOut      = "the time budget ended before the atom_site coordinates were fully read: atom counts, residue counts and altloc fraction not extracted"
	atomSiteNotReached    = "the read limit ended before any atom_site coordinates: atom counts, residue counts and altloc fraction not extracted"
)

// result returns the statistics, or nil statistics with a warning when the loop
// was cut off or ran past a limit.
func (r *atomSiteReader) result(complete bool) (*AtomStats, map[compoundInstance]instanceFacts, string) {
	tally := r.tally
	instances := tally.instanceFacts(complete)
	if tally.overflow != "" {
		return nil, instances, fmt.Sprintf("atom_site has more distinct %s than the parser limit allows: atom counts, residue counts and altloc fraction not extracted", tally.overflow)
	}
	if !complete {
		return nil, instances, atomSiteCutOffWarning
	}
	stats := AtomStats{
		AtomCount:       tally.atomCount,
		ModeledResidues: len(tally.residues),
		ProteinChains:   len(tally.chains),
	}
	if r.conformers.overflow {
		return nil, instances, fmt.Sprintf("atom_site has more than %d polymer residues: atom counts, residue counts and altloc fraction not extracted", maxIndexedResidues)
	}
	if fraction, counted := r.conformers.counts(false, nil).AltlocFraction(); counted {
		stats.AltlocFraction = fraction
		stats.altlocCounted = true
	}
	stats.MemberCount = wholeModelStates(tally.modelCount, tally)
	if stats.AtomCount == 0 {
		return nil, instances, ""
	}
	return &stats, instances, ""
}

// atomSiteHasIHMModels reports whether the coordinate loop has an
// ihm_model_id column, which only integrative (IHM) files have.
func atomSiteHasIHMModels(document *Document) bool {
	table := document.Table("_atom_site")
	return table != nil && slices.Contains(table.Columns, "ihm_model_id")
}

func readAtomSite(document *Document) (*AtomStats, map[compoundInstance]instanceFacts, string) {
	table := document.Table("_atom_site")
	if table == nil {
		if document.timedOut {
			return nil, map[compoundInstance]instanceFacts{}, atomSiteTimedOut
		}
		if document.truncated {
			return nil, map[compoundInstance]instanceFacts{}, atomSiteNotReached
		}
		return nil, map[compoundInstance]instanceFacts{}, ""
	}
	reader := document.atomSite
	if reader == nil {
		reader = newAtomSiteReader(table.Columns)
		for _, row := range table.Rows {
			reader.add(row)
		}
	}
	return reader.result(table.Complete && !document.timedOut)
}

// wholeModelStates returns how many whole-model states the coordinates hold, nil when fewer than
// two: the coordinate models when there are several, otherwise the altloc letters on every polymer
// residue. Whether such letters make an ensemble is for the model's type to say.
func wholeModelStates(modelCount int, tally *coordinateTally) *int {
	if modelCount > 1 {
		return &modelCount
	}
	if len(tally.residues) == 0 {
		return nil
	}
	var shared map[string]struct{}
	for residue := range tally.residues {
		letters := tally.positions[residue]
		if shared == nil {
			shared = make(map[string]struct{}, len(letters))
			for letter := range letters {
				shared[letter] = struct{}{}
			}
			continue
		}
		for letter := range shared {
			if _, present := letters[letter]; !present {
				delete(shared, letter)
			}
		}
	}
	if len(shared) < 2 {
		return nil
	}
	count := len(shared)
	return &count
}

func isWater(compound string) bool {
	switch compound {
	case "HOH", "DOD", "WAT", "H2O":
		return true
	default:
		return false
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
