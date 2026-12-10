package cif

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// ResidueRMSFVersion identifies the rule of the residue rows' rmsf (rmsfAccumulator): the members,
// the atoms, how atoms are matched across members and how their values make a residue's. Bump it
// when the rule changes, together with ResidueRowsVersion, so stored rows are read again.
const ResidueRMSFVersion = "1.0.0"

// maxRMSFAtoms bounds the heavy atoms of the first member the RMSF keeps (19GS, an ensemble of 67
// model frames, has 3,354; the largest prod Ensemble about 11,000). Each takes about 100 bytes, so
// the limit keeps them under about 40 MB besides the limits of ReadCoordinateIndex. A file past it
// gets no rmsf, never a partial one.
const maxRMSFAtoms = 400_000

// residueRMSF adds up the RMSF of a residue's atoms: the residue's value is their mean.
type residueRMSF struct {
	sum   float64
	atoms int
}

// plus pools the atoms of two parts of one residue (mergeConformerLetters).
func (r residueRMSF) plus(other residueRMSF) residueRMSF {
	return residueRMSF{sum: r.sum + other.sum, atoms: r.atoms + other.atoms}
}

// value is the residue's RMSF in Å; nil when none of its atoms has one.
func (r residueRMSF) value() *float64 {
	if r.atoms == 0 {
		return nil
	}
	mean := r.sum / float64(r.atoms)
	return &mean
}

// rmsfAccumulator keeps the positions of the heavy atoms of a file's polymer residues across its
// members, for the RMSF of each residue (schema v0.4.0, "Residue rows": ensemble positional spread).
// It is the rule of the website's structure-tracks.ts and of hetstar's ensembleRmsf, so the values
// agree wherever the site shows one:
//
//   - The members are the file's (fileMembers): its model frames when it has several, else the
//     alternate location letters every polymer residue carries. With fewer than two there is no
//     RMSF.
//   - An atom is a heavy atom (isHydrogenAtom) of a polymer residue of the first member, the
//     residue as the conformer counts key it (conformerResidueKey), matched across members by atom
//     name and alternate location letter. Of the members an altloc letter makes, member k holds the
//     atoms with letter k and every atom without a member letter, matched by atom name with the
//     member letter read as none: the frames the website builds for the viewer
//     (altloc-ensemble.ts).
//   - An atom's RMSF is the root mean square deviation of its position from its mean position over
//     the members that hold it, at least two (the population form, no superposition, no weights).
//   - A residue's RMSF is the unweighted mean over its atoms that have one.
//
// The members are known only once the read is complete (the letters every residue carries), so it
// keeps every heavy atom of the first frame with its position there, and adds the later frames'
// positions as offsets from it. A row repeated within a member counts once, the first.
type rmsfAccumulator struct {
	residues map[string]*rmsfResidue
	// atoms counts the atoms kept; maxAtoms is maxRMSFAtoms (lower in tests). overflow is set once
	// the atoms ran past it, and the RMSF is then left out.
	atoms    int
	maxAtoms int
	overflow bool
}

// rmsfResidue is the kept atoms of one residue of the first frame, in file order. byLabel says the
// residue is keyed by label numbering (conformerResidueKey); authorKey is its author numbering and
// type (rmsfResidueAuthorKey), on which joinedResidues joins the two parts of one residue.
type rmsfResidue struct {
	atoms     []rmsfAtom
	byLabel   bool
	authorKey string
}

// rmsfAtom is one heavy atom of the first frame and its positions across the later frames.
type rmsfAtom struct {
	name  string
	altID string
	// order is the atom's place among the atoms kept, in file order: of an atom both parts of a
	// residue hold, joinedResidues keeps the first.
	order int
	// origin is the atom's position in the first frame. The later frames add their offsets from it
	// (offset, squared), which keeps the variance exact to float64 for atoms far from the origin of
	// the coordinates.
	origin  [3]float64
	offset  [3]float64
	squared float64
	// frames counts the frames that hold the atom, the first included; lastFrame is the last one.
	frames    int
	lastFrame int
}

func newRMSFAccumulator() *rmsfAccumulator {
	return &rmsfAccumulator{residues: map[string]*rmsfResidue{}, maxAtoms: maxRMSFAtoms}
}

func (a *rmsfAccumulator) addAtom(atom polymerAtom) {
	// The conformer counts take the same rows (conformerAccumulator.addAtom), so an atom counts
	// here only where it counts for the residue's other values.
	if a.overflow || isHydrogenAtom(atom.element, atom.atomName) ||
		!plainCopyText(atom.labelAsymID, atom.labelSeqID, atom.altID, atom.atomName, atom.element, atom.occupancy) {
		return
	}
	position, ok := parsePosition(atom.x, atom.y, atom.z)
	if !ok {
		return
	}
	key, byLabel := conformerResidueKey(atom)
	residue := a.residues[key]
	if atom.frame == 0 {
		a.addFirstFrameAtom(key, byLabel, residue, atom, position)
		return
	}
	if residue == nil {
		return
	}
	kept := residue.find(atom.atomName, atom.altID)
	if kept == nil || kept.lastFrame == atom.frame {
		return
	}
	var squared float64
	for axis := range position {
		offset := position[axis] - kept.origin[axis]
		kept.offset[axis] += offset
		squared += offset * offset
	}
	kept.squared += squared
	kept.frames++
	kept.lastFrame = atom.frame
}

// addFirstFrameAtom keeps an atom of the first frame; residue is its residue, nil when it is the
// residue's first, keyed by key (byLabel: by label numbering). key is a new string
// (conformerResidueKey joins it), so it is kept as it is.
func (a *rmsfAccumulator) addFirstFrameAtom(key string, byLabel bool, residue *rmsfResidue, atom polymerAtom, position [3]float64) {
	if residue != nil && residue.find(atom.atomName, atom.altID) != nil {
		return
	}
	if a.atoms >= a.maxAtoms {
		a.overflow = true
		a.residues = nil
		return
	}
	if residue == nil {
		residue = &rmsfResidue{byLabel: byLabel, authorKey: rmsfResidueAuthorKey(atom, byLabel)}
		a.residues[key] = residue
	}
	residue.atoms = append(residue.atoms, rmsfAtom{
		name:   strings.Clone(atom.atomName),
		altID:  strings.Clone(atom.altID),
		order:  a.atoms,
		origin: position,
		frames: 1,
	})
	a.atoms++
}

// find returns the residue's kept atom with a name and letter; nil when it has none. Residues have
// a few dozen atoms, so a scan is enough.
func (r *rmsfResidue) find(name string, altID string) *rmsfAtom {
	for index := range r.atoms {
		if r.atoms[index].name == name && r.atoms[index].altID == altID {
			return &r.atoms[index]
		}
	}
	return nil
}

// rmsfResidueAuthorKey is a residue's author numbering and type as its first atom gives them
// (authorIdentity, then the compound): a new string, empty when the atom gives no author number
// of its own.
func rmsfResidueAuthorKey(atom polymerAtom, byLabel bool) string {
	if byLabel && atom.authSeqFromLabel {
		return ""
	}
	identity := authorIdentity(atom.chain, atom.authSeqID, atom.insCode)
	if identity == "" {
		return ""
	}
	return identity + "\x00" + atom.compound
}

// joinedResidues returns the residues by key with each residue read in two parts joined into one,
// as the member rule joins them (conformerAccumulator.residueLetters): a residue keyed by author
// numbering (its rows had no label numbering) joins the residue keyed by label numbering whose
// rows give the same author numbering and type, when exactly one does. Both keys then give the
// joined residue, since a mapping may place the author-keyed part on a row of its own. Apart, each
// part of an altloc ensemble's residue would hold one letter and give no spread. An atom both parts
// hold counts once: the copy first in the file, followed through the later frames.
func (a *rmsfAccumulator) joinedResidues() map[string]*rmsfResidue {
	// labelKeyByAuthorKey maps a label-keyed residue's author numbering and type to its key; empty
	// when two label-keyed residues give the same.
	labelKeyByAuthorKey := map[string]string{}
	for key, residue := range a.residues {
		if !residue.byLabel || residue.authorKey == "" {
			continue
		}
		if _, taken := labelKeyByAuthorKey[residue.authorKey]; taken {
			labelKeyByAuthorKey[residue.authorKey] = ""
			continue
		}
		labelKeyByAuthorKey[residue.authorKey] = key
	}
	joined := make(map[string]*rmsfResidue, len(a.residues))
	var authorKeys []string
	for key, residue := range a.residues {
		if !residue.byLabel && labelKeyByAuthorKey[residue.authorKey] != "" {
			authorKeys = append(authorKeys, key)
			continue
		}
		joined[key] = &rmsfResidue{atoms: slices.Clone(residue.atoms), byLabel: residue.byLabel, authorKey: residue.authorKey}
	}
	for _, authorKey := range authorKeys {
		part := a.residues[authorKey]
		target := joined[labelKeyByAuthorKey[part.authorKey]]
		for _, atom := range part.atoms {
			kept := target.find(atom.name, atom.altID)
			switch {
			case kept == nil:
				target.atoms = append(target.atoms, atom)
			case atom.order < kept.order:
				*kept = atom
			}
		}
		joined[authorKey] = target
	}
	return joined
}

// residueValues applies the rule to the members of the complete read: the RMSF of each residue
// with an atom that has one, by its key (joinedResidues). It returns none when there are no
// members; none and a warning when the atoms ran past maxAtoms. It fails for a member source it
// does not know.
func (a *rmsfAccumulator) residueValues(members *Members) (map[string]residueRMSF, string, error) {
	if members == nil {
		return nil, "", nil
	}
	if a.overflow {
		return nil, fmt.Sprintf(tooManyRMSFAtomsWarning, a.maxAtoms), nil
	}
	values := map[string]residueRMSF{}
	for key, residue := range a.joinedResidues() {
		var value residueRMSF
		switch members.Source {
		case MembersFromModelFrames:
			value = residue.frameRMSF()
		case MembersFromAltlocLetters:
			value = residue.letterRMSF(members.Letters)
		default:
			return nil, "", fmt.Errorf("unknown member source %q", members.Source)
		}
		if value.atoms > 0 {
			values[key] = value
		}
	}
	return values, "", nil
}

// frameRMSF is the residue's RMSF when the members are model frames: each atom's spread over the
// frames that hold it, at least two.
func (r *rmsfResidue) frameRMSF() residueRMSF {
	var value residueRMSF
	for _, atom := range r.atoms {
		if atom.frames < 2 {
			continue
		}
		frameCount := float64(atom.frames)
		var meanSquared float64
		for axis := range atom.offset {
			mean := atom.offset[axis] / frameCount
			meanSquared += mean * mean
		}
		value.sum += math.Sqrt(max(0, atom.squared/frameCount-meanSquared))
		value.atoms++
	}
	return value
}

// letterRMSF is the residue's RMSF when the members are alternate location letters (one frame).
// Member k holds the atoms with letter k and every atom without a member letter; an atom of a
// member letter is matched by its name alone. So an atom without a member letter is in every
// member at one position and has an RMSF of 0, unless atoms of the same name carry member letters:
// it then stands in for the members whose letter it lacks.
func (r *rmsfResidue) letterRMSF(letters []string) residueRMSF {
	byLetter := map[string]map[string][3]float64{}
	for _, atom := range r.atoms {
		if slices.Contains(letters, atom.altID) {
			if byLetter[atom.name] == nil {
				byLetter[atom.name] = map[string][3]float64{}
			}
			byLetter[atom.name][atom.altID] = atom.origin
		}
	}
	var value residueRMSF
	for _, atom := range r.atoms {
		switch {
		case slices.Contains(letters, atom.altID):
			// Counted with its name below, once.
		case atom.altID == "" && byLetter[atom.name] != nil:
			// Stands in for the members whose letter its name lacks, below.
		default:
			value.atoms++
		}
	}
	// Names in file order, so the sum does not depend on map order.
	seen := map[string]bool{}
	for _, atom := range r.atoms {
		positionsByLetter := byLetter[atom.name]
		if positionsByLetter == nil || seen[atom.name] {
			continue
		}
		seen[atom.name] = true
		shared := r.find(atom.name, "")
		positions := make([][3]float64, 0, len(letters))
		for _, letter := range letters {
			if position, held := positionsByLetter[letter]; held {
				positions = append(positions, position)
			} else if shared != nil {
				positions = append(positions, shared.origin)
			}
		}
		if len(positions) < 2 {
			continue
		}
		value.sum += positionSpread(positions)
		value.atoms++
	}
	return value
}

// positionSpread is the root mean square deviation of positions from their mean.
func positionSpread(positions [][3]float64) float64 {
	positionCount := float64(len(positions))
	var mean [3]float64
	for _, position := range positions {
		for axis := range position {
			mean[axis] += position[axis] / positionCount
		}
	}
	var squared float64
	for _, position := range positions {
		for axis := range position {
			offset := position[axis] - mean[axis]
			squared += offset * offset
		}
	}
	return math.Sqrt(squared / positionCount)
}

// parsePosition reads an atom's coordinates; false when one is missing or not a finite number.
func parsePosition(x string, y string, z string) ([3]float64, bool) {
	var position [3]float64
	for axis, raw := range [3]string{x, y, z} {
		if raw == "" {
			return [3]float64{}, false
		}
		parsed, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
			return [3]float64{}, false
		}
		position[axis] = parsed
	}
	return position, true
}

// residueRMSFOf is the RMSF of a residue the read kept under keys (one key, or the two parts a
// mapping merged; when the read joined the parts, both keys give one value, and pooling it with
// itself keeps the mean); nil when the file has none or no atom of the residue has one.
func (index CoordinateIndex) residueRMSFOf(keys []string) *float64 {
	if index.rmsf == nil {
		return nil
	}
	var pooled residueRMSF
	for _, key := range keys {
		pooled = pooled.plus(index.rmsf[key])
	}
	return pooled.value()
}

// ResidueRMSFMethod describes, for the run that records a read's residue rows, how their rmsf was
// computed across the file's members (rmsfAccumulator). The API returns it as the parameters of the
// rmsf source, beside the run's rule for which rows a file gets (fields.rows: rmsf is on the
// whole-residue row only). Keep it next to the rule, so a change to one changes the other.
func ResidueRMSFMethod(members Members) map[string]any {
	method := map[string]any{
		"rules_version":  ResidueRMSFVersion,
		"members_from":   string(members.Source),
		"member_count":   members.Count,
		"atom_selection": "heavy atoms (element not H or D, by atom name when the file gives no element) of the polymer residues of the first member",
		"atom_match":     "residue, atom name and alternate location letter; with altloc_letters members, member k holds the atoms with letter k (matched by name) and every atom without a member letter",
		"superposition":  "none",
		"per_atom":       "root mean square deviation of the atom's position from its mean over the members that hold it, at least 2",
		"aggregation":    "unweighted mean over the residue's atoms with a value",
		"pooling":        MemberPooling(members.Count),
		"unit":           "Å",
	}
	if len(members.Letters) > 0 {
		method["member_letters"] = slices.Clone(members.Letters)
	}
	return method
}
