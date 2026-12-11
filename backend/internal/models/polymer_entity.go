package models

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

type PolymerEntity struct {
	ID                uuid.UUID
	ProteinSequenceID uuid.UUID
	Metadata          PolymerEntityMetadata
	CreatedAt         time.Time
}

type PolymerEntityMetadata struct {
	LabelEntityID   *string                         `json:"label_entity_id,omitempty"`
	Description     *string                         `json:"description,omitempty"`
	SourceOrganisms []PolymerEntityOrganism         `json:"source_organisms,omitempty"`
	Construct       *string                         `json:"construct,omitempty"`
	Mutations       []string                        `json:"mutations,omitempty"`
	MutationsRaw    *string                         `json:"mutations_raw,omitempty"`
	MutationsStatus *MutationsStatus                `json:"mutations_status,omitempty"`
	UniProtMappings []PolymerEntityUniProtReference `json:"uniprot_mappings,omitempty"`

	// The four fields below are set only from the archive: by the archive sync, the archive
	// import and the annotation fill job.

	// HostOrganisms are the organisms the entity was expressed in.
	HostOrganisms []PolymerEntityOrganism `json:"host_organisms,omitempty"`
	// TaxonomyLineageIDs are the NCBI taxonomy IDs of the source organisms and of every taxon
	// above them, in ascending order.
	TaxonomyLineageIDs []int                     `json:"taxonomy_lineage_ids,omitempty"`
	PfamDomains        []PolymerEntityPfamDomain `json:"pfam_domains,omitempty"`
	// EnzymeClasses are the entity's EC numbers and every enzyme class above them, for example
	// 4, 4.2, 4.2.1 and 4.2.1.1.
	EnzymeClasses []string `json:"enzyme_classes,omitempty"`
}

// PolymerEntityPfamDomain is a Pfam family the archive annotates the entity with.
type PolymerEntityPfamDomain struct {
	Accession string `json:"accession"`
	Name      string `json:"name,omitempty"`
}

// MutationsStatus tells how much of MutationsRaw was read into Mutations.
type MutationsStatus string

const (
	// MutationsStatusParsed means every token of the raw text is a plain substitution.
	MutationsStatusParsed MutationsStatus = "parsed"
	// MutationsStatusNeedsReview means some token is not a plain substitution; only the
	// plain ones are listed in Mutations and the original text is in MutationsRaw.
	MutationsStatusNeedsReview MutationsStatus = "needs_review"
	// MutationsStatusNone means the raw text names no mutation.
	MutationsStatusNone MutationsStatus = "none"
)

type PolymerEntityOrganism struct {
	ScientificName string `json:"scientific_name"`
	NCBITaxonomyID *int   `json:"ncbi_taxonomy_id,omitempty"`
}

type PolymerEntityUniProtReference struct {
	Accession      string                 `json:"accession"`
	Source         UniProtReferenceSource `json:"source"`
	UniProtRelease *string                `json:"unp_release,omitempty"`
}

type UniProtReferenceSource string

const (
	UniProtReferenceSourceSIFTS     UniProtReferenceSource = "sifts"
	UniProtReferenceSourceStructRef UniProtReferenceSource = "struct_ref"
	UniProtReferenceSourceAlignment UniProtReferenceSource = "alignment"
)

// UnmarshalJSON reads mutations stored before they became a list, when they were one
// comma-joined string.
func (metadata *PolymerEntityMetadata) UnmarshalJSON(data []byte) error {
	type plain PolymerEntityMetadata
	stored := struct {
		*plain
		Mutations json.RawMessage `json:"mutations"`
	}{plain: (*plain)(metadata)}
	if err := json.Unmarshal(data, &stored); err != nil {
		return fmt.Errorf("decode polymer entity metadata: %w", err)
	}
	metadata.Mutations = nil
	if len(stored.Mutations) == 0 || string(stored.Mutations) == "null" {
		return nil
	}
	var list []string
	if err := json.Unmarshal(stored.Mutations, &list); err == nil {
		if len(list) > 0 {
			metadata.Mutations = list
		}
		return nil
	}
	var joined string
	if err := json.Unmarshal(stored.Mutations, &joined); err != nil {
		return fmt.Errorf("decode polymer entity mutations: %w", err)
	}
	metadata.Mutations = SplitMutations(joined)
	return nil
}

// SplitMutations splits RCSB's comma-joined mutation text into substitution strings.
func SplitMutations(joined string) []string {
	var mutations []string
	for _, part := range strings.FieldsFunc(joined, func(r rune) bool { return r == ',' || r == ';' }) {
		if mutation := strings.TrimSpace(part); mutation != "" {
			mutations = append(mutations, mutation)
		}
	}
	return mutations
}

// mutationSubstitutionPattern matches a one-letter substitution such as C54T: the
// original residue, its position, and the new residue.
var mutationSubstitutionPattern = regexp.MustCompile(`^[A-Z][1-9][0-9]*[A-Z]$`)

// IsMutationSubstitution reports whether value is one plain substitution such as C54T.
func IsMutationSubstitution(value string) bool {
	return mutationSubstitutionPattern.MatchString(value)
}

// ParseMutations reads RCSB's mutation text. Only plain substitutions become list
// entries; anything else (ENGINEERED MUTATION, DELETION, A(-3)G) is left to the caller to
// keep as raw text, flagged by MutationsStatusNeedsReview, and never guessed. The schema
// migration V20261023090200 applies the same rule to stored data.
func ParseMutations(raw string) ([]string, MutationsStatus) {
	var accepted []string
	tokens := SplitMutations(raw)
	for _, token := range tokens {
		if IsMutationSubstitution(token) {
			accepted = append(accepted, token)
		}
	}
	switch {
	case len(tokens) == 0:
		return nil, MutationsStatusNone
	case len(accepted) < len(tokens):
		return accepted, MutationsStatusNeedsReview
	default:
		return accepted, MutationsStatusParsed
	}
}

// SameMutationText reports whether two raw mutation texts hold the same tokens in the same
// order, whatever separators (, or ;) and whitespace they use.
func SameMutationText(first string, second string) bool {
	return slices.Equal(SplitMutations(first), SplitMutations(second))
}

// DepositorPolymerEntity holds the polymer-entity values a depositor supplies on an
// entry request. They are matched to extracted entities by LabelEntityID.
type DepositorPolymerEntity struct {
	LabelEntityID   string                  `json:"label_entity_id"`
	Construct       *string                 `json:"construct,omitempty"`
	Mutations       []string                `json:"mutations,omitempty"`
	SourceOrganisms []PolymerEntityOrganism `json:"source_organisms,omitempty"`
}
