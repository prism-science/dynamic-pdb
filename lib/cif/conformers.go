package cif

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// ResidueCountVersion identifies the rules of the conformer counts ReadCoordinateIndex returns.
// The coordinate-index job stores it with the counts of every read; bump it when a rule changes, so
// stored counts can be told apart and read again.
const ResidueCountVersion = "1.1.0"

// minConformerOccupancy is the occupancy an alternate position needs on at least one heavy atom of
// its residue to count (researchers' answer of 17 Nov, Q1). conformer_count and altloc_fraction use
// it both: altloc_fraction is ConformerCounts.AltlocFraction.
const minConformerOccupancy = 0.1

// ResidueKey names how the residues of a file were told apart.
type ResidueKey string

const (
	// ResidueKeyLabel: label chain + label residue number + residue type (_atom_site.label_asym_id,
	// label_seq_id, label_comp_id), so two residue types at one position stay two residues.
	ResidueKeyLabel ResidueKey = "label"
	// ResidueKeyAuthor: author chain + residue number + insertion code + residue type, for files
	// without label numbering (PDB format).
	ResidueKeyAuthor ResidueKey = "author"
	// ResidueKeyMapped: residues without label numbering in the file were given it through the
	// entry's deposited mmCIF (_pdbx_poly_seq_scheme, ResidueMapping); every residue is keyed by
	// label numbering.
	ResidueKeyMapped ResidueKey = "mapped"
	// ResidueKeyMixed: some residues are keyed by label numbering (from the file or mapped) and
	// some by author numbering: rows without label numbering that no mapping covered (phenix writes
	// "?" as the label_seq_id of some DNA chains).
	ResidueKeyMixed ResidueKey = "mixed"
)

// ResidueConformers is one row of a file's conformer counts: how many residues of a type have a
// number of conformers.
type ResidueConformers struct {
	ResidueType    string
	ConformerCount int
	Residues       int
}

// ConformerCounts is what the conformer counting found in one file's first model.
//
// A residue's conformer count is the number of its alternate location letters whose highest
// occupancy on a heavy atom of that residue is at least 0.1; a residue with none has 1. Letters
// found only on hydrogens never count, and atoms without a letter (shared by every conformer) are
// not a position of their own. Whether the counts apply is for the caller to decide: a file with
// more than one model frame, or the file of an Ensemble model, is an ensemble, and ensembles get no
// conformer counts.
type ConformerCounts struct {
	// Rows are in (ResidueType, ConformerCount) order; empty when the first model has no polymer
	// residues.
	Rows []ResidueConformers
	// Key is how residues were told apart; empty when there are none.
	Key ResidueKey
	// Residues counts the polymer residues; MultiConformerResidues those with 2 or more conformers.
	Residues               int
	MultiConformerResidues int
	// MultipleModelFrames is set when the file has coordinate rows of a model after the first,
	// whatever they hold: more than one _atom_site.pdbx_PDB_model_num, or more than one MODEL with
	// coordinate records.
	MultipleModelFrames bool
	// AuthorKeyedResidues counts the residues still keyed by author numbering: a mapping
	// (CoordinateIndex.ConformersMapped) may give them label numbering.
	AuthorKeyedResidues int
	// MappingConflicts counts the residues a mapping left keyed by author numbering because the
	// label residue it names is a different residue of the file: the file's own label numbering
	// differs from the deposited one there. Only ConformersMapped sets it.
	MappingConflicts int
	// MergedLettersDropped counts the alternate location letters left out when a mapped residue
	// merged with the file's label rows of the same residue and the two had more than
	// maxAltPositionsPerResidue letters together. Only ConformersMapped sets it.
	MergedLettersDropped int
}

const (
	mappingConflictsWarning     = "%d residues kept author numbering: the deposited mmCIF gives each the label numbering of a different residue in this file"
	mergedLettersDroppedWarning = "%d alternate location letters were left out of conformer counts: a residue mapped to label numbering has more than %d with its label rows"
)

// MappingWarnings says what a mapping (CoordinateIndex.ConformersMapped) could not do; empty for
// counts read without one.
func (counts ConformerCounts) MappingWarnings() []string {
	var warnings []string
	if counts.MappingConflicts > 0 {
		warnings = append(warnings, fmt.Sprintf(mappingConflictsWarning, counts.MappingConflicts))
	}
	if counts.MergedLettersDropped > 0 {
		warnings = append(warnings, fmt.Sprintf(mergedLettersDroppedWarning, counts.MergedLettersDropped, maxAltPositionsPerResidue))
	}
	return warnings
}

// AltlocFraction is the share of the counted residues with two or more conformers: the model's
// altloc_fraction. The researchers asked for one rule for conformer_count and altloc_fraction (17
// Nov, Q1), so both come from the same residues, key, hydrogen test and floor. False when no
// residue was counted.
func (counts ConformerCounts) AltlocFraction() (float64, bool) {
	if counts.Residues == 0 {
		return 0, false
	}
	return float64(counts.MultiConformerResidues) / float64(counts.Residues), true
}

// conformerResidue is one residue of the first model: its type, its alternate location letters,
// and the sums its residue rows take their values from. author is set for a residue keyed by author
// numbering, so a mapping can give it label numbering; label is the file's label numbering of a
// residue keyed by label numbering. authorOfLabel is the author numbering the rows of a residue
// keyed by label numbering give (authorIdentity), empty when they give none: a mapped residue merges
// with it only when both name the same author residue.
type conformerResidue struct {
	compound      string
	letters       map[string]*letterTally
	author        *authorResidue
	label         labelResidue
	authorOfLabel string
	// letterOrder holds, for each letter in letters, when the first model first gave it: lower is
	// earlier in the file (Members.Letters). Residues merged by a mapping do not have it.
	letterOrder map[string]int
	// whole sums the residue's heavy atoms in every conformer and model frame: the values of its
	// whole-residue row.
	whole valueSums
	// members sums the residue's atoms, hydrogens included, per model frame, in frame order, for
	// the member report (ResidueRows.MemberRows): one entry per frame with an atom of the residue,
	// of which only those with a heavy atom give report rows.
	members []memberSums
}

// memberSums is a residue's atoms in one model frame, summed as wwPDB's validation report sums them:
// every atom, hydrogens and deuteriums included, for OWAB; every atom but hydrogen, deuterium kept,
// for the average occupancy. heavy says the member has a heavy atom of the residue; letters are the
// alternate location letters its heavy atoms carry, in the order read, at most
// maxAltPositionsPerResidue (the report repeats the residue's values on each letter's row, so a
// letter past the limit only loses a repeated row).
type memberSums struct {
	frame           int
	every           valueSums
	withoutHydrogen valueSums
	heavy           bool
	letters         []string
}

func (m *memberSums) add(atom polymerAtom) {
	m.every.add(atom)
	if !isProtiumAtom(atom.element, atom.atomName) {
		m.withoutHydrogen.add(atom)
	}
	if isHydrogenAtom(atom.element, atom.atomName) {
		return
	}
	m.heavy = true
	if atom.altID != "" && !slices.Contains(m.letters, atom.altID) && len(m.letters) < maxAltPositionsPerResidue {
		m.letters = append(m.letters, strings.Clone(atom.altID))
	}
}

// plus is both members' atoms together: m's letters first, then other's new ones, up to the limit.
// It shares no letters slice with either.
func (m memberSums) plus(other memberSums) memberSums {
	letters := slices.Clone(m.letters)
	for _, letter := range other.letters {
		if !slices.Contains(letters, letter) && len(letters) < maxAltPositionsPerResidue {
			letters = append(letters, letter)
		}
	}
	return memberSums{
		frame: m.frame, every: m.every.plus(other.every), withoutHydrogen: m.withoutHydrogen.plus(other.withoutHydrogen),
		heavy: m.heavy || other.heavy, letters: letters,
	}
}

// mergeMembers is the members of two parts of one residue, each in frame order: one entry per frame
// either has, the two parts' atoms pooled where both have the frame.
func mergeMembers(left []memberSums, right []memberSums) []memberSums {
	merged := make([]memberSums, 0, len(left)+len(right))
	for len(left) > 0 || len(right) > 0 {
		switch {
		case len(right) == 0 || (len(left) > 0 && left[0].frame < right[0].frame):
			merged = append(merged, left[0].plus(memberSums{}))
			left = left[1:]
		case len(left) == 0 || right[0].frame < left[0].frame:
			merged = append(merged, right[0].plus(memberSums{}))
			right = right[1:]
		default:
			merged = append(merged, left[0].plus(right[0]))
			left, right = left[1:], right[1:]
		}
	}
	return merged
}

// frameModel is a model frame with a heavy atom of a residue, and the model number the file gives
// it (the member report's PDB_model_num).
type frameModel struct {
	frame int
	model string
}

// letterTally is one alternate location letter of a residue, from the heavy atoms of the first model
// that carry it: the highest occupancy (conformer counts) and the sums of its conformer row.
type letterTally struct {
	highest float64
	sums    valueSums
}

// authorResidue is a residue's author numbering and type, as a PDB-format file writes them.
type authorResidue struct {
	chain, seq, insCode, compound string
}

// identity is the residue's authorIdentity.
func (r authorResidue) identity() string {
	return authorIdentity(r.chain, r.seq, r.insCode)
}

// authorIdentity joins an author chain, residue number and insertion code into one new string (it
// shares no memory with the row); empty when there is no number.
func authorIdentity(chain string, seq string, insCode string) string {
	if seq == "" {
		return ""
	}
	return chain + "\x00" + seq + "\x00" + insCode
}

// conformerAccumulator keeps the residues of the first model with their alternate location letters.
type conformerAccumulator struct {
	residues       map[string]*conformerResidue
	skipped        int
	lettersDropped int
	// keptLetters counts the letters kept so far, over every residue: the next letterOrder.
	keptLetters int
	// maxResidues is maxIndexedResidues (lower in tests); overflow is set once the residues ran
	// past it, and ReadCoordinateIndex then refuses the file.
	maxResidues int
	overflow    bool
	// frameCount counts the model frames with a heavy atom of a residue (frames only grow: a model
	// the file returns to is a new frame); lastFrame is the latest. frames lists them for the member
	// report while keepMembers and until membersOverflow.
	frameCount int
	lastFrame  int
	frames     []frameModel
	// keepMembers says the read asked for the member report (WithMemberReport): only then are the
	// per-frame sums kept, so a read without it keeps none.
	keepMembers bool
	// memberEntries counts the residues' memberSums; maxMembers is maxResidueMembers (lower in
	// tests). Past it membersOverflow is set and no more are kept: the rows are still complete,
	// the member report is left out.
	memberEntries   int
	maxMembers      int
	membersOverflow bool
}

func newConformerAccumulator() *conformerAccumulator {
	return &conformerAccumulator{residues: map[string]*conformerResidue{}, maxResidues: maxIndexedResidues, maxMembers: maxResidueMembers}
}

// addHeavyAtom adds a heavy atom to a residue's whole-residue sums and to its sums for the atom's
// model frame.
func (a *conformerAccumulator) addHeavyAtom(residue *conformerResidue, atom polymerAtom) {
	residue.whole.add(atom)
	if a.frameCount == 0 || a.lastFrame != atom.frame {
		a.frameCount++
		a.lastFrame = atom.frame
		if a.keepMembers && !a.membersOverflow {
			a.frames = append(a.frames, frameModel{frame: atom.frame, model: memberModel(atom)})
		}
	}
	a.addMemberAtom(residue, atom)
}

// addMemberAtom adds an atom, heavy or hydrogen, to a residue's sums for the atom's model frame (the
// member report), when the read keeps them.
func (a *conformerAccumulator) addMemberAtom(residue *conformerResidue, atom polymerAtom) {
	if !a.keepMembers {
		return
	}
	if last := len(residue.members) - 1; last >= 0 && residue.members[last].frame == atom.frame {
		residue.members[last].add(atom)
		return
	}
	if a.memberEntries >= a.maxMembers {
		a.membersOverflow = true
		return
	}
	a.memberEntries++
	residue.members = append(residue.members, memberSums{frame: atom.frame})
	residue.members[len(residue.members)-1].add(atom)
}

// memberModel is the model number the file gives an atom's frame; its frame's place in the file
// (from 1) when the file gives none it can keep.
func memberModel(atom polymerAtom) string {
	if atom.model == "" || !plainCopyText(atom.model) {
		return strconv.Itoa(atom.frame + 1)
	}
	return strings.Clone(atom.model)
}

func (a *conformerAccumulator) addAtom(atom polymerAtom) {
	if a.overflow {
		return
	}
	if !plainCopyText(atom.labelAsymID, atom.labelSeqID, atom.altID, atom.atomName, atom.element, atom.occupancy) {
		if atom.firstModel {
			a.skipped++
		}
		return
	}
	key, byLabel := conformerResidueKey(atom)
	if !atom.firstModel {
		// A later model frame adds its atoms to the values of a residue of the first model (its
		// hydrogens to the member report only); it never adds residues or letters, so the rows are
		// keyed by the first model's residues.
		residue, seen := a.residues[key]
		if !seen {
			return
		}
		if isHydrogenAtom(atom.element, atom.atomName) {
			a.addMemberAtom(residue, atom)
			return
		}
		a.addHeavyAtom(residue, atom)
		return
	}
	residue, seen := a.residues[key]
	if !seen {
		if len(a.residues) >= a.maxResidues {
			a.overflow = true
			return
		}
		residue = &conformerResidue{compound: strings.Clone(atom.compound)}
		if byLabel {
			residue.label = labelResidue{asymID: strings.Clone(atom.labelAsymID), seqID: strings.Clone(atom.labelSeqID)}
			if !atom.authSeqFromLabel {
				residue.authorOfLabel = authorIdentity(atom.chain, atom.authSeqID, atom.insCode)
			}
		} else {
			residue.author = &authorResidue{
				chain: strings.Clone(atom.chain), seq: strings.Clone(atom.authSeqID),
				insCode: strings.Clone(atom.insCode), compound: residue.compound,
			}
		}
		a.residues[key] = residue
	}
	if isHydrogenAtom(atom.element, atom.atomName) {
		a.addMemberAtom(residue, atom)
		return
	}
	a.addHeavyAtom(residue, atom)
	if atom.altID == "" {
		return
	}
	occupancy := parseOccupancy(atom.occupancy)
	letter, seenLetter := residue.letters[atom.altID]
	switch {
	case seenLetter:
		letter.highest = max(letter.highest, occupancy)
	case len(residue.letters) >= maxAltPositionsPerResidue:
		a.lettersDropped++
		return
	default:
		if residue.letters == nil {
			residue.letters = map[string]*letterTally{}
			residue.letterOrder = map[string]int{}
		}
		// The row's strings share memory with the line or buffer they were read from, so the kept
		// key is a clone.
		kept := strings.Clone(atom.altID)
		letter = &letterTally{highest: occupancy}
		residue.letters[kept] = letter
		residue.letterOrder[kept] = a.keptLetters
		a.keptLetters++
	}
	letter.sums.add(atom)
}

// conformerResidueKey keys a residue by label chain, label number and type where the row has label
// numbering (byLabel), else by author chain, number, insertion code and type. The two kinds start
// with different letters, so they never collide.
func conformerResidueKey(atom polymerAtom) (key string, byLabel bool) {
	if atom.labelAsymID != "" && atom.labelSeqID != "" {
		return labelResidueKey(atom.labelAsymID, atom.labelSeqID, atom.compound), true
	}
	return "A\x00" + atom.chain + "\x00" + atom.authSeqID + "\x00" + atom.insCode + "\x00" + atom.compound, false
}

func labelResidueKey(asymID string, seqID string, compound string) string {
	return "L\x00" + asymID + "\x00" + seqID + "\x00" + compound
}

// conformerCount is the number of letters with a heavy atom at or above the occupancy floor,
// minimum 1.
func (r *conformerResidue) conformerCount() int {
	counted := 0
	for _, letter := range r.letters {
		if letter.highest >= minConformerOccupancy {
			counted++
		}
	}
	return max(1, counted)
}

// counts sums up the residues; multipleModelFrames is what the reader saw of the file's models. With
// a mapping, a residue keyed by author numbering that the mapping knows takes label numbering; when
// that names a residue the file already keys by label numbering, the two are one residue and their
// letters are merged.
func (a *conformerAccumulator) counts(multipleModelFrames bool, mapping *ResidueMapping) ConformerCounts {
	result := a.residuesMapped(mapping)
	residues := result.residues
	counts := ConformerCounts{
		Residues: len(residues), MultipleModelFrames: multipleModelFrames, AuthorKeyedResidues: result.authorKeyed,
		MappingConflicts: result.conflicts, MergedLettersDropped: result.lettersDropped,
	}
	switch {
	case result.authorKeyed > 0 && result.labelKeyed+result.mapped > 0:
		counts.Key = ResidueKeyMixed
	case result.authorKeyed > 0:
		counts.Key = ResidueKeyAuthor
	case result.mapped > 0:
		counts.Key = ResidueKeyMapped
	case result.labelKeyed > 0:
		counts.Key = ResidueKeyLabel
	default:
		// No residues: no key.
	}
	type rowKey struct {
		residueType    string
		conformerCount int
	}
	rows := map[rowKey]int{}
	for _, residue := range residues {
		count := residue.conformerCount()
		if count >= 2 {
			counts.MultiConformerResidues++
		}
		rows[rowKey{residueType: residue.compound, conformerCount: count}]++
	}
	keys := slices.SortedFunc(maps.Keys(rows), func(left, right rowKey) int {
		return cmp.Or(cmp.Compare(left.residueType, right.residueType), cmp.Compare(left.conformerCount, right.conformerCount))
	})
	counts.Rows = make([]ResidueConformers, 0, len(keys))
	for _, key := range keys {
		counts.Rows = append(counts.Rows, ResidueConformers{ResidueType: key.residueType, ConformerCount: key.conformerCount, Residues: rows[key]})
	}
	return counts
}

// mappedResidues are a file's residues with a mapping applied: how many are keyed by the file's
// label numbering, by mapped label numbering and by author numbering; conflicts counts the author
// residues left unmapped because their label residue is another residue of the file, lettersDropped
// the letters left out when two rows of one residue merged. mappedLabels holds the label numbering
// of each residue (by its key in residues) that took it from the mapping, merged ones included.
// readKeys holds, for each such residue, the keys the read kept its parts under: its author key, and
// the file's label key first when the two merged (readKeysOf).
type mappedResidues struct {
	residues                        map[string]*conformerResidue
	mappedLabels                    map[string]labelResidue
	readKeys                        map[string][]string
	labelKeyed, mapped, authorKeyed int
	conflicts, lettersDropped       int
}

// readKeysOf is the keys the read kept a residue's parts under, by its key in residues: the residue's
// own key unless a mapping renumbered it.
func (m mappedResidues) readKeysOf(key string) []string {
	if keys, renumbered := m.readKeys[key]; renumbered {
		return keys
	}
	return []string{key}
}

// residuesMapped gives the residues keyed by author numbering the label numbering the mapping knows.
// A mapped residue whose label residue the file already has merges with it only when the file's label
// rows give the same author numbering; otherwise they are two residues and the mapped one keeps its
// author key (a conflict). Author residues are taken in key order, so the result does not depend on
// map order.
func (a *conformerAccumulator) residuesMapped(mapping *ResidueMapping) mappedResidues {
	result := mappedResidues{residues: a.residues, mappedLabels: map[string]labelResidue{}, readKeys: map[string][]string{}}
	for _, residue := range a.residues {
		if residue.author == nil {
			result.labelKeyed++
		} else {
			result.authorKeyed++
		}
	}
	if mapping == nil || result.authorKeyed == 0 {
		return result
	}
	result.residues = make(map[string]*conformerResidue, len(a.residues))
	authorKeys := make([]string, 0, result.authorKeyed)
	for key, residue := range a.residues {
		if residue.author == nil {
			result.residues[key] = residue
		} else {
			authorKeys = append(authorKeys, key)
		}
	}
	slices.Sort(authorKeys)
	result.authorKeyed = 0
	for _, key := range authorKeys {
		residue := a.residues[key]
		label, known := mapping.label(*residue.author)
		if !known {
			result.residues[key] = residue
			result.authorKeyed++
			continue
		}
		labelKey := labelResidueKey(label.asymID, label.seqID, residue.compound)
		existing, seen := result.residues[labelKey]
		switch {
		case !seen:
			result.residues[labelKey] = residue
			result.mappedLabels[labelKey] = label
			result.readKeys[labelKey] = []string{key}
			result.mapped++
		case existing.author == nil && existing.authorOfLabel != "" && existing.authorOfLabel == residue.author.identity():
			merged, dropped := mergeConformerLetters(existing, residue)
			result.residues[labelKey] = merged
			result.mappedLabels[labelKey] = label
			result.readKeys[labelKey] = []string{labelKey, key}
			result.lettersDropped += dropped
			result.mapped++
		default:
			result.residues[key] = residue
			result.authorKeyed++
			result.conflicts++
		}
	}
	return result
}

// mergeConformerLetters is one residue with the letters of both: the highest occupancy of each
// letter and the sums of both, existing's letters first and other's in letter order up to
// maxAltPositionsPerResidue. Its whole-residue sums are both residues' together, and so are its
// members' (mergeMembers). It returns how many of other's letters were left out.
func mergeConformerLetters(existing *conformerResidue, other *conformerResidue) (*conformerResidue, int) {
	merged := &conformerResidue{
		compound: existing.compound, label: existing.label, authorOfLabel: existing.authorOfLabel,
		whole: existing.whole.plus(other.whole), members: mergeMembers(existing.members, other.members),
	}
	if len(existing.letters) > 0 {
		merged.letters = make(map[string]*letterTally, len(existing.letters))
		for letter, tally := range existing.letters {
			copied := *tally
			merged.letters[letter] = &copied
		}
	}
	dropped := 0
	for _, letter := range slices.Sorted(maps.Keys(other.letters)) {
		tally := other.letters[letter]
		kept, seen := merged.letters[letter]
		switch {
		case seen:
			kept.highest = max(kept.highest, tally.highest)
			kept.sums = kept.sums.plus(tally.sums)
		case len(merged.letters) >= maxAltPositionsPerResidue:
			dropped++
		default:
			if merged.letters == nil {
				merged.letters = map[string]*letterTally{}
			}
			copied := *tally
			merged.letters[letter] = &copied
		}
	}
	return merged, dropped
}

// isHydrogenAtom tells a hydrogen (or deuterium) by its element, or, when the file gives none, by
// its atom name: an H or D after any leading digits ("1HB", "HD21").
func isHydrogenAtom(element string, atomName string) bool {
	switch element {
	case "H", "D":
		return true
	case "":
		name := hydrogenAtomName(atomName)
		return strings.HasPrefix(name, "H") || strings.HasPrefix(name, "D")
	default:
		return false
	}
}

// isProtiumAtom tells a hydrogen that is not a deuterium, as isHydrogenAtom does: element H, or,
// when the file gives none, an H after any leading digits of the atom name.
func isProtiumAtom(element string, atomName string) bool {
	switch element {
	case "H":
		return true
	case "":
		return strings.HasPrefix(hydrogenAtomName(atomName), "H")
	default:
		return false
	}
}

// hydrogenAtomName is an atom name as isHydrogenAtom reads it: upper case, without spaces and
// leading digits.
func hydrogenAtomName(atomName string) string {
	return strings.TrimLeft(strings.ToUpper(strings.TrimSpace(atomName)), "0123456789")
}
