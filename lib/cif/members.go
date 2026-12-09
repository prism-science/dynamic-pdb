package cif

import (
	"cmp"
	"maps"
	"slices"
)

// MemberSource names where the members of an ensemble file come from (Members).
type MemberSource string

const (
	// MembersFromModelFrames: the file has several model frames, and each frame is a member.
	MembersFromModelFrames MemberSource = "model_frames"
	// MembersFromAltlocLetters: the file has one model frame, and every polymer residue of it
	// carries the same alternate location letters; each letter is a member.
	MembersFromAltlocLetters MemberSource = "altloc_letters"
)

// Members is how many whole-model states a file's coordinates hold: the model's member_count
// (schema v0.3.0, "Counts"). Whether they make an ensemble is for the model's type to say.
type Members struct {
	// Count is 2 or more.
	Count  int
	Source MemberSource
	// Letters are the members' alternate location letters, in the order the file first gives
	// them; empty when the members are model frames.
	Letters []string
}

// MemberCount is the file's member count (Members.Count); nil when it has no members.
func (index CoordinateIndex) MemberCount() *int {
	if index.Members == nil {
		return nil
	}
	return &index.Members.Count
}

// fileMembers applies the member rule to one complete read of a file's coordinates; nil when the
// file holds fewer than two whole-model states, or when the read cannot tell how many.
//
//   - frames counts the model frames that hold a coordinate row of any kind (polymer, ligand or
//     water). With 2 or more, each frame is a member.
//   - With one frame, the members are the alternate location letters found on a heavy atom of
//     every polymer residue of it (conformers, the polymer rule of ReadCoordinateIndex). Any
//     occupancy counts: an altloc ensemble of N members gives each letter about 1/N, below the
//     floor of the conformer counts once N passes 10.
//   - A residue with more letters than the accumulator keeps (maxAltPositionsPerResidue), a
//     polymer row the accumulator could not read, or one of droppedRows may hide a letter, so they
//     give no members rather than too few. droppedRows counts the first model's coordinate rows
//     the reader left out before the accumulator saw them: a chain, residue or compound field
//     that is not plain text.
func fileMembers(frames, droppedRows int, conformers *conformerAccumulator) *Members {
	if frames > 1 {
		return &Members{Count: frames, Source: MembersFromModelFrames}
	}
	if frames == 0 || droppedRows > 0 || conformers.overflow || conformers.lettersDropped > 0 || conformers.skipped > 0 {
		return nil
	}
	letters, complete := conformers.sharedLetters()
	if !complete || len(letters) < 2 {
		return nil
	}
	return &Members{Count: len(letters), Source: MembersFromAltlocLetters, Letters: letters}
}

// sharedLetters returns the alternate location letters every residue of the first model carries
// on a heavy atom, in the order the file first gives them; none when there are no residues.
// complete is false when a residue joined from two parts (residueLetters) has more letters than one
// residue keeps.
func (a *conformerAccumulator) sharedLetters() (letters []string, complete bool) {
	// first holds each shared letter's earliest order among the residues read so far.
	var first map[string]int
	for _, residue := range a.residueLetters() {
		if len(residue) > maxAltPositionsPerResidue {
			return nil, false
		}
		if first == nil {
			first = residue
			continue
		}
		for letter, order := range first {
			residueOrder, present := residue[letter]
			if !present {
				delete(first, letter)
				continue
			}
			first[letter] = min(order, residueOrder)
		}
	}
	return slices.SortedFunc(maps.Keys(first), func(left, right string) int {
		return cmp.Compare(first[left], first[right])
	}), true
}

// residueLetters returns each residue's letters with the order the file first gives them. A
// residue read in two parts, its rows with label numbering and those without
// (mergeConformerLetters), is one residue: an author-keyed residue joins the label-keyed residue of
// its compound whose rows give the same author numbering, when exactly one does. Without the join
// the two parts' letters would not overlap, and the file would show no members.
func (a *conformerAccumulator) residueLetters() []map[string]int {
	// labelByAuthor maps a label-keyed residue's author numbering and compound to its key; empty
	// when two label-keyed residues give the same.
	labelByAuthor := map[string]string{}
	for key, residue := range a.residues {
		if residue.author != nil || residue.authorOfLabel == "" {
			continue
		}
		identity := residue.authorOfLabel + "\x00" + residue.compound
		if _, taken := labelByAuthor[identity]; taken {
			labelByAuthor[identity] = ""
			continue
		}
		labelByAuthor[identity] = key
	}
	residues := make(map[string]map[string]int, len(a.residues))
	for key, residue := range a.residues {
		target := key
		if residue.author != nil {
			if labelKey := labelByAuthor[residue.author.identity()+"\x00"+residue.compound]; labelKey != "" {
				target = labelKey
			}
		}
		letters, seen := residues[target]
		if !seen {
			letters = make(map[string]int, len(residue.letterOrder))
			residues[target] = letters
		}
		for letter, order := range residue.letterOrder {
			if earlier, present := letters[letter]; !present || order < earlier {
				letters[letter] = order
			}
		}
	}
	return slices.Collect(maps.Values(residues))
}

// pdbModelFrames counts the model frames of a PDB-format file that hold a coordinate record. In a
// file with MODEL records each MODEL block is a frame, and a MODEL record without an ENDMDL before
// it ends the block before it; a coordinate record outside the blocks (before the first MODEL
// record, or after an ENDMDL record) opens no frame. A file without MODEL records is one frame.
type pdbModelFrames struct {
	// count is the frames ended so far; open is set once the current frame has a coordinate record.
	count int
	open  bool
	// models is set at the file's first MODEL record; inModel from a MODEL record to its block's end.
	models  bool
	inModel bool
}

// model starts a frame at a MODEL record.
func (f *pdbModelFrames) model() {
	if f.inModel {
		f.end()
	}
	// The coordinate records before the first MODEL record lie outside every block.
	f.open = false
	f.models = true
	f.inModel = true
}

// endModel ends the frame at an ENDMDL record; one outside a MODEL block changes nothing.
func (f *pdbModelFrames) endModel() {
	if !f.inModel {
		return
	}
	f.end()
	f.inModel = false
}

// coordinate records an ATOM or HETATM record.
func (f *pdbModelFrames) coordinate() {
	if f.models && !f.inModel {
		return
	}
	f.open = true
}

// end closes the frame still open at the end of the file; a frame without a coordinate record
// does not count.
func (f *pdbModelFrames) end() {
	if f.open {
		f.count++
		f.open = false
	}
}
