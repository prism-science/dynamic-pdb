package cif

import "strings"

func mmcifProgram(document *Document) Program {
	if software := document.Table("_software"); software != nil {
		var chosen []string
		for _, row := range software.Rows {
			if strings.Contains(strings.ToLower(software.Value(row, "classification")), "refinement") {
				chosen = row
				break
			}
		}
		if chosen == nil && len(software.Rows) > 0 {
			chosen = software.Rows[len(software.Rows)-1]
		}
		if chosen != nil {
			if name := software.Value(chosen, "name"); name != "" {
				return Program{Name: name, Version: CleanVersion(software.Value(chosen, "version"))}
			}
		}
	}
	if computing, ok := document.Scalar("_computing.structure_refinement"); ok {
		return splitProgram(computing)
	}
	return Program{}
}

func splitProgram(raw string) Program {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Program{}
	}
	if open := strings.LastIndex(raw, "("); open > 0 && strings.HasSuffix(raw, ")") {
		return Program{
			Name:    strings.TrimSpace(raw[:open]),
			Version: CleanVersion(strings.TrimSuffix(raw[open+1:], ")")),
		}
	}
	fields := strings.Fields(raw)
	if len(fields) > 1 && startsWithDigit(strings.TrimPrefix(fields[len(fields)-1], "v")) {
		return Program{
			Name:    strings.Join(fields[:len(fields)-1], " "),
			Version: CleanVersion(strings.TrimPrefix(fields[len(fields)-1], "v")),
		}
	}
	return Program{Name: raw}
}

// CleanVersion reads a version the way refinement programs write it. PHENIX puts two parts
// around a colon. A version first (a release or a development build) is the version, and what
// follows it is a build tag; a component name first is followed by the version:
//
//	2.0_5824: ???                         -> 2.0_5824 (the build tag is unknown)
//	1.21.2_5108: 0e26e8b                  -> 1.21.2_5108
//	dev_2006: ???                         -> dev_2006 (a development build)
//	phenix.refine: 1.8.2_1309             -> 1.8.2_1309
//	phenix.ensemble_refinement: dev_5366  -> dev_5366
//
// A component name alone, "?" and an empty part are no version.
func CleanVersion(raw string) string {
	parts := strings.Split(raw, ":")
	first := strings.TrimSpace(parts[0])
	if !isComponentName(first) {
		return knownVersion(first)
	}
	if len(parts) == 1 {
		return ""
	}
	return knownVersion(strings.TrimSpace(parts[len(parts)-1]))
}

// isComponentName tells a program component, such as phenix.refine or PHENIX.REFINE, from a
// version such as 1.21.2_5419, dev_5366 or v1.8: it starts with a letter and has a dot followed
// by a letter.
func isComponentName(text string) bool {
	text = strings.TrimPrefix(text, "(")
	dot := strings.LastIndex(text, ".")
	return text != "" && isASCIILetter(text[0]) && dot > 0 && dot+1 < len(text) && isASCIILetter(text[dot+1])
}

func isASCIILetter(char byte) bool {
	return (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z')
}

func knownVersion(version string) string {
	if version == "" || strings.Trim(version, "?") == "" {
		return ""
	}
	return version
}

func startsWithDigit(value string) bool {
	return value != "" && value[0] >= '0' && value[0] <= '9'
}
