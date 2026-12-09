package cif

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// RefinementSummary is what a refinement program wrote about the model it produced, in the
// header of that model's coordinate file: its own name and version, and the statistics it
// computed for the model. A statistic is nil when the header does not state it, or states it
// twice with different values.
type RefinementSummary struct {
	// Program is the refinement program the header names. It is empty when the header names
	// none, or names several.
	Program Program
	RWork   *float64
	RFree   *float64
	// Clashscore is the MolProbity all-atom clashscore. Only a PDB-format header states it.
	Clashscore *float64
	// RamachandranOutliers is the share of Ramachandran outliers in percent, as the header
	// writes it (0.22 for "0.22 %"). Only a PDB-format header states it.
	RamachandranOutliers *float64
	// HeaderEnded is true when the text reaches the coordinates or is the whole file, so a
	// statistic missing here is missing from the file. False means the read limit cut the
	// header: a missing statistic may come later in the file.
	HeaderEnded bool
}

// ReadRefinementSummary reads the refinement summary from the header of a structure file. Set
// truncated when text is only the head of a larger file. Only what comes before the
// coordinates is read.
func ReadRefinementSummary(text string, format StructureFormat, truncated bool) (RefinementSummary, error) {
	switch format {
	case FormatPDB:
		return pdbRefinementSummary(text, truncated), nil
	case FormatMMCIF:
		return mmcifRefinementSummary(text, truncated), nil
	default:
		return RefinementSummary{}, fmt.Errorf("unknown structure format %d", format)
	}
}

// PDB REMARK 3 labels, with their spaces collapsed.
const (
	remarkProgram          = "PROGRAM"
	remarkRWork            = "R VALUE (WORKING SET)"
	remarkRFree            = "FREE R VALUE"
	remarkClashscore       = "ALL-ATOM CLASHSCORE"
	remarkRamachandranPlot = "RAMACHANDRAN PLOT"
	remarkOutliers         = "OUTLIERS"
)

// pdbRefinementSummary reads the REMARK 3 records ahead of the coordinates. PHENIX writes:
//
//	REMARK   3   PROGRAM     : PHENIX (2.0_5824: ???)
//	REMARK   3   R VALUE            (WORKING SET) : 0.1578
//	REMARK   3   FREE R VALUE                     : 0.1803
//	REMARK   3  MOLPROBITY STATISTICS.
//	REMARK   3    ALL-ATOM CLASHSCORE : 4.82
//	REMARK   3    RAMACHANDRAN PLOT:
//	REMARK   3      OUTLIERS :  0.22 %
//	REMARK   3    ROTAMER:
//	REMARK   3      OUTLIERS :  0.51 %
//
// A label with nothing after its colon ("RAMACHANDRAN PLOT:") opens a group. The next such
// label, a line without a colon or an empty line ends it. That is how the Ramachandran
// OUTLIERS line is told from the rotamer one.
func pdbRefinementSummary(text string, truncated bool) RefinementSummary {
	if truncated {
		// A line cut off at the end could hold a cut-off number.
		text = text[:strings.LastIndexByte(text, '\n')+1]
	}
	var program, rWork, rFree, clashscore, ramachandran headerValue
	headerEnded := !truncated
	group := ""
	for rest := text; rest != ""; {
		var line string
		line, rest, _ = strings.Cut(rest, "\n")
		line = strings.TrimRight(line, "\r")
		record := recordName(line)
		if record == "ATOM" || record == "HETATM" || record == "MODEL" {
			headerEnded = true
			break
		}
		if record != "REMARK" || slice(line, 6, 10) != "3" {
			continue
		}
		label, value, hasColon := strings.Cut(slice(line, 10, len(line)), ":")
		label = strings.Join(strings.Fields(label), " ")
		value = strings.TrimSpace(value)
		switch {
		case !hasColon || label == "":
			// A section title, a table row or an empty line.
			group = ""
			continue
		case value == "":
			group = label
			continue
		}
		switch label {
		case remarkProgram:
			program.add(value)
		case remarkRWork:
			rWork.add(value)
		case remarkRFree:
			rFree.add(value)
		case remarkClashscore:
			clashscore.add(value)
		case remarkOutliers:
			if group == remarkRamachandranPlot {
				ramachandran.add(strings.TrimSuffix(value, "%"))
			}
		default:
			// REMARK 3 has many more labels (resolution, B factors, TLS groups, ...). The summary
			// reads only the ones above; any other label is skipped, not an error.
		}
	}
	return RefinementSummary{
		Program:              program.program(),
		RWork:                rWork.number(),
		RFree:                rFree.number(),
		Clashscore:           clashscore.number(),
		RamachandranOutliers: ramachandran.number(),
		HeaderEnded:          headerEnded,
	}
}

// mmcifRefinementSummary reads the non-looped _refine R factors and the refinement program. A
// header written as a loop (two refinements) gives no R factors, because the file does not say
// which row is the model's. No mmCIF item holds the clashscore or the Ramachandran outliers.
func mmcifRefinementSummary(text string, truncated bool) RefinementSummary {
	var document *Document
	if truncated {
		document = ParseTruncated(text)
	} else {
		document = Parse(text)
	}
	return RefinementSummary{
		Program:     refinementProgram(document),
		RWork:       headerNumber(document, "_refine.ls_R_factor_R_work"),
		RFree:       headerNumber(document, "_refine.ls_R_factor_R_free"),
		HeaderEnded: !truncated || document.Table("_atom_site") != nil,
	}
}

// refinementProgram names the program of the _software rows classified as refinement, or else
// _computing.structure_refinement. Unlike mmcifProgram it never falls back to another row.
// Rows that name different refinement programs name none. So does a _software loop the read
// limit cut, because a later row could name another one.
func refinementProgram(document *Document) Program {
	if software := document.Table("_software"); software != nil {
		if !software.Complete {
			return Program{}
		}
		var found Program
		for _, row := range software.Rows {
			if !strings.Contains(strings.ToLower(software.Value(row, "classification")), "refinement") {
				continue
			}
			program := Program{Name: software.Value(row, "name"), Version: CleanVersion(software.Value(row, "version"))}
			if program.Name == "" || (found != (Program{}) && program != found) {
				return Program{}
			}
			found = program
		}
		if found != (Program{}) {
			return found
		}
	}
	if computing, ok := document.Scalar("_computing.structure_refinement"); ok {
		return splitProgram(computing)
	}
	return Program{}
}

// headerValue is the one value a header states for an item. A second, different statement makes
// the item ambiguous, and it is then read as not stated.
type headerValue struct {
	text      string
	set       bool
	ambiguous bool
}

func (v *headerValue) add(text string) {
	text = strings.TrimSpace(text)
	switch {
	case text == "":
	case !v.set:
		v.text, v.set = text, true
	case v.text != text:
		v.ambiguous = true
	}
}

func (v headerValue) stated() (string, bool) {
	return v.text, v.set && !v.ambiguous
}

// number is the stated value when it is a finite number; text such as PHENIX's NULL is none.
func (v headerValue) number() *float64 {
	text, ok := v.stated()
	if !ok {
		return nil
	}
	value, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return nil
	}
	return &value
}

func (v headerValue) program() Program {
	text, ok := v.stated()
	if !ok {
		return Program{}
	}
	return splitProgram(text)
}
