package cif

import (
	"cmp"
	"fmt"
	"iter"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
)

// ResidueRowsVersion identifies the rules of the residue rows ReadCoordinateIndex returns
// (CoordinateIndex.ResidueRows): which rows a file gets and how their values are computed. The
// coordinate-index job stores it with the rows of every read; bump it when a rule changes, so stored
// rows can be told apart and read again. It is separate from CoordinateIndexVersion and
// ResidueCountVersion, so a change here does not read the chains or the conformer counts again.
// 1.1.0: the whole-residue rows of a file with two or more members carry rmsf (ResidueRMSFVersion).
const ResidueRowsVersion = "1.1.0"

// ResidueRow is one row of a file's residue data, keyed by label chain, label residue number,
// residue type and alternate location letter (schema v0.4.0, "Residue rows").
//
// A whole-residue row (AltID empty) describes the residue with all its conformers and, in a file
// with several model frames, all its frames; every numbered residue has exactly one. A conformer row
// (AltID set) describes the heavy atoms that carry one alternate location letter; only residues with
// letters on heavy atoms have them. A value sits on the row it describes and is never repeated:
// ConformerCount and RMSF only on the whole-residue row; Occupancy on conformer rows, and on the
// whole-residue row of a residue without letters only.
type ResidueRow struct {
	LabelAsymID string
	LabelSeqID  int
	LabelCompID string
	// AuthAsymID, AuthSeqID and InsCode are the residue's author numbering; empty (nil) when the
	// file gives none or the number is not an integer.
	AuthAsymID string
	AuthSeqID  *int
	InsCode    string
	// AltID is the alternate location letter of a conformer row, empty for the whole-residue row.
	AltID string
	// Key says where the label numbering came from: the file (ResidueKeyLabel) or the mapping
	// through the entry's deposited mmCIF (ResidueKeyMapped).
	Key ResidueKey
	// BIso and Occupancy are the row's values (wholeResidueValues, conformerRowValues); nil when
	// none of its heavy atoms states the value (BIso also when they all have occupancy 0), and
	// Occupancy nil on the whole-residue row of a split residue or of a file with several model
	// frames.
	BIso      *float64
	Occupancy *float64
	// ConformerCount is the residue's conformer count (the rule of ConformerCounts), on the
	// whole-residue row only. Whether it applies (not for ensembles) is for the reader to decide.
	ConformerCount *int
	// RMSF is the residue's RMSF in Å across the file's members (rmsfAccumulator), on the
	// whole-residue row of a file with two or more members only; nil when no atom of the residue
	// has one. The read does not know the model's type, so a Multiconformer file whose residues
	// all carry the same letters gets one too: a reader of the stored rows shows it only where the
	// API does (httpapi residueRMSFShown: Ensembles of X-ray crystallography entries).
	RMSF *float64
}

// ResidueRows is what CoordinateIndex.ResidueRows found: the rows in label order, and the residues
// left out.
type ResidueRows struct {
	// Rows are ordered by LabelAsymID, LabelSeqID and LabelCompID; a residue's whole-residue row
	// comes first, then its conformer rows in letter order.
	Rows []ResidueRow
	// Residues counts the whole-residue rows; ConformerRows the conformer rows.
	Residues      int
	ConformerRows int
	// Unnumbered counts the residues left out because they have no integer label residue number:
	// keyed by author numbering that no mapping covered, or a label_seq_id that is not an integer.
	// A residue row needs label numbering (ResidueData.label_seq_id is required).
	Unnumbered int
	// ConformerRowsWritten is false when the file's split residues got no conformer rows
	// (conformerRowsWritten).
	ConformerRowsWritten bool
	// Members is how many members a file with several model frames (an ensemble) pools in its
	// whole-residue rows: its member count (rowMembers). 1 for a file with one model.
	Members int
	// report holds what MemberRows returns; nil for a file with one model frame, and when the file
	// had more residue and frame pairs than a read keeps. reportLeftOutAt is that limit when it did,
	// else 0.
	report          *memberReport
	reportLeftOutAt int
	// RMSFMembers are the members the rows' rmsf was computed across (ResidueRMSFMethod); nil
	// when no row has one.
	RMSFMembers *Members
}

// MemberRow is one row of a file's member report: a residue's values in one model frame, keyed as
// wwPDB keys the rows of its validation report (model number, label chain, residue number, residue
// type and alternate location letter).
type MemberRow struct {
	// ModelNum is the model number the file gives the frame (memberModel).
	ModelNum    string
	LabelAsymID string
	LabelSeqID  int
	LabelCompID string
	// AltID is empty for a residue the member does not split; a split residue has one row per
	// letter and no row without one, as in wwPDB's report.
	AltID string
	// OWAB and AverageOccupancy are the residue's values in the member (memberRowValues), the same
	// on each of its letter rows.
	OWAB             *float64
	AverageOccupancy *float64
}

// memberReport is the residues of the rows, in row order, with their sums per model frame, and the
// file's frames in order.
type memberReport struct {
	frames   []frameModel
	residues []reportResidue
}

type reportResidue struct {
	labelAsymID string
	labelSeqID  int
	labelCompID string
	members     []memberSums
}

// memberRowsLeftOutWarning is the read warning for a member report left out at the limit.
const memberRowsLeftOutWarning = "the member report was left out: the file has more than %d residue and model frame pairs"

// MemberRowsWarning says that the member report was left out; empty when it was not.
func (rows ResidueRows) MemberRowsWarning() string {
	if rows.reportLeftOutAt == 0 {
		return ""
	}
	return fmt.Sprintf(memberRowsLeftOutWarning, rows.reportLeftOutAt)
}

// MemberRows returns the rows of the file's member report, member by member in file order, each
// member's residues in the order of Rows. Only a file with several model frames, read with
// WithMemberReport, has them (none when MemberRowsWarning says the report was left out). A member gives a residue a row when it has heavy
// atoms of it: one row, or, when they carry alternate location letters, one per letter in letter
// order, each with the residue's values in the member.
func (rows ResidueRows) MemberRows() iter.Seq[MemberRow] {
	return func(yield func(MemberRow) bool) {
		if rows.report == nil {
			return
		}
		offsets, residuesInFrames := rows.report.residuesByFrame()
		// next is each residue's first member not yet visited: a residue's members are in frame
		// order, and the frames are visited in order. Members in frames the report does not list
		// (hydrogens only, in a frame without a heavy atom) are passed over.
		next := make([]int, len(rows.report.residues))
		for at, frame := range rows.report.frames {
			for _, index := range residuesInFrames[offsets[at]:offsets[at+1]] {
				residue := rows.report.residues[index]
				for residue.members[next[index]].frame < frame.frame {
					next[index]++
				}
				member := residue.members[next[index]]
				next[index]++
				if !member.heavy {
					continue
				}
				row := MemberRow{
					ModelNum: frame.model, LabelAsymID: residue.labelAsymID, LabelSeqID: residue.labelSeqID,
					LabelCompID: residue.labelCompID,
				}
				row.OWAB, row.AverageOccupancy = memberRowValues(member)
				if len(member.letters) == 0 {
					if !yield(row) {
						return
					}
					continue
				}
				for _, letter := range slices.Sorted(slices.Values(member.letters)) {
					row.AltID = letter
					if !yield(row) {
						return
					}
				}
			}
		}
	}
}

// residuesByFrame lists, for each of the report's frames in order, the residues with sums in that
// frame, in row order: residues[offsets[at]:offsets[at+1]] for frames[at]. It is a counting sort,
// so writing a report takes time in proportion to the residue and frame pairs kept, never to
// frames x residues (a sparse ensemble has many frames with few residues each).
func (report *memberReport) residuesByFrame() (offsets []int, residues []int) {
	// Every member with a heavy atom has its frame listed: addHeavyAtom lists a frame before it adds
	// the atom to a member. A frame missing from the list (a member of hydrogens only) leaves its
	// pairs out, never misplaces them.
	position := func(frame int) (int, bool) {
		return slices.BinarySearchFunc(report.frames, frame, func(listed frameModel, frame int) int {
			return cmp.Compare(listed.frame, frame)
		})
	}
	offsets = make([]int, len(report.frames)+1)
	for _, residue := range report.residues {
		for _, member := range residue.members {
			if at, listed := position(member.frame); listed {
				offsets[at+1]++
			}
		}
	}
	for at := 1; at < len(offsets); at++ {
		offsets[at] += offsets[at-1]
	}
	residues = make([]int, offsets[len(report.frames)])
	filled := slices.Clone(offsets[:len(report.frames)])
	for index, residue := range report.residues {
		for _, member := range residue.members {
			if at, listed := position(member.frame); listed {
				residues[filled[at]] = index
				filled[at]++
			}
		}
	}
	return offsets, residues
}

// unnumberedResiduesWarning is the read warning for residues left out of the residue rows.
const unnumberedResiduesWarning = "%d residues were left out of the residue rows: they have no integer label residue number (no mapping through the deposited mmCIF covered them)"

// UnnumberedWarning says how many residues the rows left out; empty when none.
func (rows ResidueRows) UnnumberedWarning() string {
	if rows.Unnumbered == 0 {
		return ""
	}
	return fmt.Sprintf(unnumberedResiduesWarning, rows.Unnumbered)
}

// ResidueRows returns the residue rows of the file's first-model residues, with the label numbering
// a mapping gave them (CoordinateIndex.Mapped). The residues are the ones the conformer counts count,
// with the same keys and merges, so a residue's ConformerCount is the one the histogram counts; a
// file with several model frames, which the counts leave out, has none. A file with several model
// frames read with WithMemberReport also gets the member report of the same residues (MemberRows).
func (index CoordinateIndex) ResidueRows() ResidueRows {
	result := ResidueRows{Rows: []ResidueRow{}, ConformerRowsWritten: conformerRowsWritten(index.multipleModelFrames)}
	if index.conformerTally == nil {
		return result
	}
	tally := index.conformerTally
	result.Members = rowMembers(index.Members, tally.frameCount)
	if index.multipleModelFrames && tally.keepMembers {
		if tally.membersOverflow {
			result.reportLeftOutAt = tally.maxMembers
		} else {
			result.report = &memberReport{frames: tally.frames}
		}
	}
	mapped := tally.residuesMapped(index.mapping)
	type numbered struct {
		label   labelResidue
		seqID   int
		key     ResidueKey
		residue *conformerResidue
		// author is the residue's author numbering (conformerResidue.authorNumbering).
		author authorResidue
		// mapKey is the residue's key in mapped.residues.
		mapKey string
	}
	residues := make([]numbered, 0, len(mapped.residues))
	for key, residue := range mapped.residues {
		label, rowKey, ok := residueLabel(key, residue, mapped.mappedLabels)
		if !ok {
			result.Unnumbered++
			continue
		}
		seqID, err := strconv.Atoi(label.seqID)
		if err != nil {
			result.Unnumbered++
			continue
		}
		residues = append(residues, numbered{label: label, seqID: seqID, key: rowKey, residue: residue, author: residue.authorNumbering(), mapKey: key})
	}
	slices.SortFunc(residues, func(left, right numbered) int {
		return cmp.Or(
			cmp.Compare(left.label.asymID, right.label.asymID),
			cmp.Compare(left.seqID, right.seqID),
			cmp.Compare(left.residue.compound, right.residue.compound),
		)
	})
	for _, entry := range residues {
		identity := ResidueRow{
			LabelAsymID: entry.label.asymID,
			LabelSeqID:  entry.seqID,
			LabelCompID: entry.residue.compound,
			AuthAsymID:  entry.author.chain,
			AuthSeqID:   integerOrNil(entry.author.seq),
			InsCode:     entry.author.insCode,
			Key:         entry.key,
		}
		whole := identity
		whole.BIso, whole.Occupancy = wholeResidueValues(entry.residue, index.multipleModelFrames)
		// The schema gives a file with several model frames no conformer_count (an ensemble), as
		// the conformer counts give it none, whatever type its models have.
		if !index.multipleModelFrames {
			count := entry.residue.conformerCount()
			whole.ConformerCount = &count
		}
		whole.RMSF = index.residueRMSFOf(mapped.readKeysOf(entry.mapKey))
		if whole.RMSF != nil {
			result.RMSFMembers = index.Members
		}
		result.Rows = append(result.Rows, whole)
		result.Residues++
		if result.report != nil {
			result.report.residues = append(result.report.residues, reportResidue{
				labelAsymID: whole.LabelAsymID, labelSeqID: whole.LabelSeqID, labelCompID: whole.LabelCompID,
				members: entry.residue.members,
			})
		}
		if !result.ConformerRowsWritten {
			continue
		}
		for _, letter := range slices.Sorted(maps.Keys(entry.residue.letters)) {
			row := identity
			row.AltID = letter
			row.BIso, row.Occupancy = conformerRowValues(entry.residue.letters[letter].sums)
			result.Rows = append(result.Rows, row)
			result.ConformerRows++
		}
	}
	return result
}

// MemberPooling is how the rmsf of an ensemble (ResidueRMSFMethod) says it pools the file's members
// (schema v0.4.1, "residue_data_sources", rmsf): each member counts once per atom, so the members
// weigh the same.
func MemberPooling(members int) string {
	return fmt.Sprintf("pooled over %d members, equal weights", members)
}

// BIsoPooling is how the b_iso of a file with several model frames (rowMembers) says it pools the
// file's members (schema v0.4.1, "Ensembles"): no member carries a weight of its own, and the value
// is the occupancy-weighted mean over the heavy atoms of all members, so a member with more atoms or
// higher occupancies in a residue counts for more there. It is not the mean of the members' values,
// which "equal weights" (MemberPooling) would suggest.
func BIsoPooling(members int) string {
	return fmt.Sprintf("pooled over %d members, no member weights; occupancy-weighted over their atoms", members)
}

// rowMembers is the N of "pooled over N members" for a file's rows: the file's member count
// (Members, the model's member_count) when its members are model frames, so the rows and
// member_count give the same number from the same read. A file with one model frame pools nothing:
// whether its letters are members is for its model's type to say, so its rows record its frames.
// frameCount is that, the model frames with a heavy atom of a residue.
func rowMembers(members *Members, frameCount int) int {
	if members == nil {
		return frameCount
	}
	switch members.Source {
	case MembersFromModelFrames:
		return members.Count
	case MembersFromAltlocLetters:
		return frameCount
	default:
		panic(fmt.Sprintf("unknown member source: %s", members.Source))
	}
}

// residueLabel is the label numbering of a residue (by its key in mappedResidues.residues) and where
// it came from; false for a residue still keyed by author numbering.
func residueLabel(key string, residue *conformerResidue, mappedLabels map[string]labelResidue) (labelResidue, ResidueKey, bool) {
	if label, mapped := mappedLabels[key]; mapped {
		return label, ResidueKeyMapped, true
	}
	if residue.author == nil {
		return residue.label, ResidueKeyLabel, true
	}
	return labelResidue{}, "", false
}

// authorNumbering is the residue's author chain, number and insertion code: as keyed for a residue
// keyed by author numbering, else as its label rows gave them (empty when they gave none).
func (r *conformerResidue) authorNumbering() authorResidue {
	if r.author != nil {
		return *r.author
	}
	parts := strings.Split(r.authorOfLabel, "\x00")
	if len(parts) != 3 {
		return authorResidue{}
	}
	return authorResidue{chain: parts[0], seq: parts[1], insCode: parts[2]}
}

// conformerRowsWritten says whether a file's split residues get conformer rows besides their
// whole-residue rows. A file with several model frames (an ensemble) gets whole-residue rows only,
// each pooled over every frame, and no row per member: the members' values go to the member report
// (MemberRows), as the researchers asked.
func conformerRowsWritten(multipleModelFrames bool) bool {
	return !multipleModelFrames
}

// wholeResidueValues are the values of a whole-residue row. b_iso is the occupancy-weighted mean B,
// sum(occupancy x B) / sum(occupancy), over the residue's heavy atoms in every conformer and, in a
// file with several model frames, every frame (definition weighted_mean; hetstar's b-iso-mean); none
// when those atoms weigh nothing (all at occupancy 0).
//
// occupancy is the mean occupancy of the heavy atoms of a residue without alternate location letters
// (definition average_occupancy; wwPDB's average_occupancy also keeps deuteriums, so the two differ
// only on a residue with a deuterium). A split residue has none here: its occupancy is given per
// conformer, on its conformer rows. A file with
// several model frames (an ensemble) has none either: the schema leaves an ensemble's occupancy
// empty.
func wholeResidueValues(residue *conformerResidue, multipleModelFrames bool) (bIso *float64, occupancy *float64) {
	bIso = residue.whole.weightedMeanB()
	if multipleModelFrames || len(residue.letters) > 0 {
		return bIso, nil
	}
	return bIso, residue.whole.meanOccupancy()
}

// conformerRowValues are the values of a conformer row: the occupancy-weighted mean B and the mean
// occupancy over the heavy atoms of the first model that carry the row's letter, not the shared
// atoms without a letter (definitions weighted_mean and average_occupancy).
//
// Approved as provisional: wwPDB's per-letter values are the residue's, repeated on each letter, so
// there is no archive reference for a conformer's own values; the rows are a Dynamic PDB extension.
func conformerRowValues(sums valueSums) (bIso *float64, occupancy *float64) {
	return sums.weightedMeanB(), sums.meanOccupancy()
}

// memberRowValues are the values of a member report row, as wwPDB's validation report computes them
// for a residue (its _pdbx_vrpt_model_instance_geometry OWAB and average_occupancy): OWAB,
// sum(occupancy x B) divided by the number of atoms, over every atom of the residue in the member,
// hydrogens and deuteriums included; average_occupancy, the mean occupancy over every atom but
// hydrogen, deuterium kept. Every letter and the shared atoms are pooled. Checked against wwPDB's
// reports of three entries with hydrogens or deuteriums: both match on every residue.
func memberRowValues(member memberSums) (owab *float64, averageOccupancy *float64) {
	return member.every.owab(), member.withoutHydrogen.meanOccupancy()
}

// runningMean adds up values and how many there are; its mean is nil while it has none.
type runningMean struct {
	sum   float64
	count int
}

func (m *runningMean) add(value float64) {
	m.sum += value
	m.count++
}

func (m runningMean) plus(other runningMean) runningMean {
	return runningMean{sum: m.sum + other.sum, count: m.count + other.count}
}

func (m runningMean) mean() *float64 {
	if m.count == 0 {
		return nil
	}
	mean := m.sum / float64(m.count)
	return &mean
}

// valueSums adds up the B-factors and occupancies of heavy atoms. weightedB and weight sum
// occupancy x B and occupancy over the atoms that state both (pairs counts them); occupancy averages
// the atoms that state an occupancy. A value that is missing, not a finite number, or a negative
// occupancy adds nothing.
type valueSums struct {
	weightedB, weight float64
	pairs             int
	occupancy         runningMean
}

func (s *valueSums) add(atom polymerAtom) {
	occupancy, hasOccupancy := parseOptionalNumber(atom.occupancy)
	if !hasOccupancy || occupancy < 0 {
		return
	}
	s.occupancy.add(occupancy)
	if b, hasB := parseOptionalNumber(atom.bIso); hasB {
		s.weightedB += occupancy * b
		s.weight += occupancy
		s.pairs++
	}
}

func (s valueSums) plus(other valueSums) valueSums {
	return valueSums{
		weightedB: s.weightedB + other.weightedB, weight: s.weight + other.weight, pairs: s.pairs + other.pairs,
		occupancy: s.occupancy.plus(other.occupancy),
	}
}

// weightedMeanB is sum(occupancy x B) / sum(occupancy); nil when the atoms weigh nothing.
func (s valueSums) weightedMeanB() *float64 {
	if s.weight <= 0 {
		return nil
	}
	mean := s.weightedB / s.weight
	return &mean
}

// owab is sum(occupancy x B) / atoms, wwPDB's OWAB; nil when no atom states both values.
func (s valueSums) owab() *float64 {
	if s.pairs == 0 {
		return nil
	}
	owab := s.weightedB / float64(s.pairs)
	return &owab
}

func (s valueSums) meanOccupancy() *float64 {
	return s.occupancy.mean()
}

// maxAtomValue is the largest B-factor or occupancy, in magnitude, that a read takes; past it the
// value counts as missing. Files write these values in a few digits, so no measurement comes near
// it. The bound keeps every sum and mean finite and inside float32, the precision the backend
// stores them at.
const maxAtomValue = math.MaxFloat32

// parseOptionalNumber reads a number a file may leave out ("" after cell or slice); false when it is
// missing, not a finite number, or past maxAtomValue.
func parseOptionalNumber(raw string) (float64, bool) {
	if raw == "" {
		return 0, false
	}
	parsed, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(parsed) || math.Abs(parsed) > maxAtomValue {
		return 0, false
	}
	return parsed, true
}

// integerOrNil reads an author residue number; nil when it is empty or not an integer.
func integerOrNil(raw string) *int {
	parsed, err := strconv.Atoi(raw)
	if err != nil {
		return nil
	}
	return &parsed
}

// Definitions name how a residue value is computed. The API returns them with each value's source
// (ResidueValueSource.definitions), by row kind: DefinitionsWholeResidue and DefinitionsConformer.
const (
	// DefinitionWeightedMean is sum(occupancy x B) / sum(occupancy) over the row's heavy atoms.
	DefinitionWeightedMean = "weighted_mean"
	// DefinitionOWAB is wwPDB's OWAB: sum(occupancy x B) / the number of atoms.
	DefinitionOWAB = "owab"
	// DefinitionAverageOccupancy is the mean occupancy over the row's atoms (wwPDB's
	// AVERAGE_OCCUPANCY).
	DefinitionAverageOccupancy = "average_occupancy"
)

// Row kinds a definition is given for.
const (
	DefinitionsWholeResidue = "whole_residue"
	DefinitionsConformer    = "conformer"
)

// ResidueRowMethods describes, for the run that records a read's residue rows, how each value of a
// row is computed: the rules of wholeResidueValues, conformerRowValues and conformerRowsWritten,
// and the conformer count's. Each value's definitions name its rule by row kind; the API returns
// them as the source's definitions and copies the rest of the field's entry into its parameters.
// Keep it next to the rules, so a change to one changes the other.
func ResidueRowMethods() map[string]any {
	heavyAtoms := "heavy atoms: element not H or D (by atom name when the file gives no element)"
	conformerRows := "conformer rows: a Dynamic PDB extension, approved as provisional; wwPDB's per-letter values are the residue's, repeated on each letter, so there is no archive reference for a conformer's own values"
	return map[string]any{
		"b_iso": map[string]any{
			"atoms":             heavyAtoms,
			"whole_residue_row": "occupancy-weighted mean B, sum(occupancy x B) / sum(occupancy), over every conformer and, with several model frames, every member; none when the atoms' occupancies sum to 0",
			"conformer_row":     "occupancy-weighted mean B over the atoms with the row's alternate location, first model",
			"definitions": map[string]any{
				DefinitionsWholeResidue: DefinitionWeightedMean,
				DefinitionsConformer:    DefinitionWeightedMean,
			},
			"provisional": conformerRows,
		},
		"occupancy": map[string]any{
			"atoms":             heavyAtoms,
			"whole_residue_row": "mean occupancy over the atoms of a residue without alternate locations; none for a split residue (its occupancy is on its conformer rows) or with several model frames (an ensemble)",
			"conformer_row":     "mean occupancy over the atoms with the row's alternate location, first model",
			"definitions": map[string]any{
				DefinitionsWholeResidue: DefinitionAverageOccupancy,
				DefinitionsConformer:    DefinitionAverageOccupancy,
			},
			"provisional": conformerRows,
		},
		"conformer_count": map[string]any{
			"rule":          "alternate location letters whose highest heavy-atom occupancy is at least 0.1, minimum 1; letters only on hydrogens never count",
			"rows":          "whole-residue row only; none for a file with several model frames (an ensemble)",
			"rules_version": ResidueCountVersion,
		},
		"rows": map[string]any{
			"model_frames": "a file with several model frames (an ensemble) gets one whole-residue row per residue of its first member, pooled over every member, and no conformer rows; each member's values go to the run's member report when one is written",
		},
	}
}
