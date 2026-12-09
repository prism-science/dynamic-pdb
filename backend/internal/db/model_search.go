package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/lib/pq"

	"dynamic-pdb/backend/internal/models"
)

// ModelSearch holds the search filters of GET /v1/models. Different filters must all match;
// several values of one filter mean any of them. Entry filters read the active revision of the
// model's entry; model filters read the model revision the row is, so they never mix two models of
// one entry. A missing value (no resolution, unknown Ligands and Cofactors, no metric value) never
// satisfies a filter that asks for a value or a range; MissingMetrics is the way to find missing
// metric values.
type ModelSearch struct {
	// Methods matches the entry's experimental method, ignoring case.
	Methods []string
	// ResolutionMin and ResolutionMax bound the entry's resolution, inclusive.
	ResolutionMin *float64
	ResolutionMax *float64
	// Organisms matches a polymer entity's source organism: a scientific name, ignoring case, or
	// an NCBI taxonomy ID for a value of digits only.
	Organisms []string
	// UniProtAccessions matches a polymer entity's UniProt mapping, ignoring case.
	UniProtAccessions []string
	// LigandsOrCofactors matches a chemical component ID in the entry's Ligands or Cofactors.
	LigandsOrCofactors []string
	// HasRelatedDatasets true matches models whose entry lists at least one related dataset,
	// false models whose entry lists none.
	HasRelatedDatasets *bool
	// RelatedDatasetRelations matches an entry listing a related dataset with one of these
	// relations; RelatedDatasetRelationUnstated also matches one that states no relation.
	RelatedDatasetRelations        []models.RelatedDatasetRelation
	RelatedDatasetRelationUnstated bool
	// SpaceGroups matches the entry's space group, ignoring case and spaces.
	SpaceGroups []string
	// CollectionTemperatureMin and CollectionTemperatureMax bound the temperature of one of the
	// entry's diffraction experiments, in kelvin, inclusive: one experiment must be within both.
	CollectionTemperatureMin *float64
	CollectionTemperatureMax *float64
	// GrowthPHMin and GrowthPHMax bound the growth pH of one of the entry's crystals, inclusive:
	// one crystal must be within both.
	GrowthPHMin *float64
	GrowthPHMax *float64
	// ReleaseDateMin and ReleaseDateMax bound the day the archive first released the entry
	// (archive_annotations.release_date), inclusive, each as YYYY-MM-DD.
	ReleaseDateMin *string
	ReleaseDateMax *string
	// Classifications, PolymerEntityTypes and OligomericStates each match the entry's archive
	// annotation of that name: the whole text, ignoring case.
	Classifications    []string
	PolymerEntityTypes []string
	OligomericStates   []string
	// MolecularWeightMin and MolecularWeightMax bound the entry's
	// archive_annotations.molecular_weight_kda, in kilodaltons, inclusive.
	MolecularWeightMin *float64
	MolecularWeightMax *float64
	// HostOrganisms matches an organism a polymer entity of the entry was expressed in, as
	// Organisms matches a source organism: by scientific name or NCBI taxonomy ID.
	HostOrganisms []string
	// TaxonIDs matches a polymer entity whose source organism is one of these NCBI taxa or lies
	// below one of them.
	TaxonIDs []int
	// PfamAccessions matches a Pfam accession of a polymer entity of the entry, ignoring case.
	PfamAccessions []string
	// EnzymeClasses matches an EC number of a polymer entity of the entry, or an enzyme class
	// above one: 4.2 matches 4.2.1.1.
	EnzymeClasses []string

	ModelTypes []models.StructureModelType
	Purposes   []models.ModelPurpose
	Sources    []models.ModelSearchSource
	// PDBIDs matches the model's own PDB ID (external_refs.pdb), ignoring case: a deposited
	// model or an archive re-refinement. Computed models carry none (researcher question 4).
	PDBIDs []string
	// AltlocFractionMin and AltlocFractionMax bound the model's own altloc_fraction, inclusive.
	AltlocFractionMin *float64
	AltlocFractionMax *float64
	// RefinementSoftware matches the software named by the model's r_work or r_free value: the
	// whole name, ignoring case.
	RefinementSoftware []string
	// Authors matches a name in the model's authors: the whole name, ignoring case.
	Authors []string
	// DataLevels matches a file of one of these levels attached to the model revision.
	DataLevels []models.ArtifactLevel
	// Compounds matches a chemical component ID in the model's coordinate file.
	Compounds []string
	// ExcludeCompoundsNeedingReview makes Compounds count only copies the reader did not mark
	// needs_review (researcher question 6). It needs Compounds.
	ExcludeCompoundsNeedingReview bool
	// ProteinChains matches a coordinate file with enough protein chains in a length range (S2).
	ProteinChains *ProteinChainFilter
	// Residues matches a coordinate file with enough residues of a type with enough conformers (S4).
	Residues *ResidueFilter
	// MetricBounds are inclusive bounds on metric values; each bound must hold.
	MetricBounds []MetricBound
	// MissingMetrics matches a model with no value for at least one of these metrics.
	MissingMetrics []models.MetricKey
	// Flagged true matches models with an open review flag, false models without one.
	Flagged *bool
	// ExcludeRemovedEntries leaves out the models of entries the PDB removed, except the entries
	// it names. Nil keeps them.
	ExcludeRemovedEntries *RemovedEntryExclusion
}

// ResidueFilter matches a model by the conformer counts of its coordinate file, as the
// coordinate-index job stored them (S3): at least MinResidues residues of one of Types, each with at
// least MinConformers conformers. Ensembles never match.
type ResidueFilter struct {
	Types         []string
	MinConformers int
	MinResidues   int
}

// MaxResidueConformers is the highest conformer count the coordinate-index job stores: the reader
// keeps at most 16 alternate location letters a residue (coordinate_index_residue_counts' check).
const MaxResidueConformers = 16

// ProteinChainFilter matches a model by the protein chains of its coordinate file, as the
// coordinate-index job stored them. MinLength and MaxLength bound a chain's deposited length
// (inclusive; a nil end is open); a chain of unknown length is never within a bound. Mode says
// which chains the bounds apply to.
type ProteinChainFilter struct {
	Mode      ProteinChainMode
	MinChains int
	MinLength *int
	MaxLength *int
}

// ProteinChainMode says which protein chains of a file a ProteinChainFilter's length bounds apply
// to.
type ProteinChainMode string

const (
	// ProteinChainsAtLeast: at least MinChains protein chains are within the bounds; other protein
	// chains may be outside them. Without a bound every protein chain counts.
	ProteinChainsAtLeast ProteinChainMode = "at_least"
	// ProteinChainsEvery: the file has at least MinChains protein chains and every one of them is
	// within the bounds. It needs a bound.
	ProteinChainsEvery ProteinChainMode = "every"
)

// MetricBound bounds one metric's value, inclusive. A nil end is open.
type MetricBound struct {
	Key models.MetricKey
	Min *float64
	Max *float64
}

// The indexed expressions below are also written, without the table name, in the index
// migrations V20261109120000 to V20261109120800, V20261204120000 to V20261204120200 and
// V20261209120000 to V20261209120700; the planner uses an index only for an expression written the
// same way.
// TestModelSearchIndexExpressions checks the two agree.
const (
	modelTypeExpression    = `(model_revisions.metadata ->> 'model_type')`
	modelPurposeExpression = `(model_revisions.metadata ->> 'purpose')`
	// archiveModelExpression is models.ModelMetadata.IsArchiveModel in SQL: the source filter's
	// "PDB archive" (researcher question 4). It is never null, so "not archive" is its negation.
	archiveModelExpression = `(coalesce(model_revisions.metadata ->> 'origin', '') = 'archive' ` +
		`or coalesce(model_revisions.metadata ->> 'model_type', '') = 'Deposited')`
	// entryResolutionExpression is null when the resolution is missing or not a number.
	entryResolutionExpression = `(case when jsonb_typeof(entry_revisions.metadata -> 'resolution') = 'number' ` +
		`then cast(entry_revisions.metadata ->> 'resolution' as numeric) end)`
	// The curated lists keep the case people gave, so they are lowercased like the search value.
	// Lowercasing JSON text keeps it valid (escapes such as \n stay lower case); uppercasing would not.
	entryLigandsExpression   = `cast(lower(cast(entry_revisions.metadata -> 'ligands' as text)) as jsonb)`
	entryCofactorsExpression = `cast(lower(cast(entry_revisions.metadata -> 'cofactors' as text)) as jsonb)`
	// entryRelatedDatasetsExpression is the entry's related datasets as a JSON array, empty when the
	// entry lists none (the stored metadata leaves the key out).
	entryRelatedDatasetsExpression = `(case when jsonb_typeof(entry_revisions.metadata -> 'related_datasets') = 'array' ` +
		`then entry_revisions.metadata -> 'related_datasets' else cast('[]' as jsonb) end)`
	// sourceOrganismsExpression lowercases the organism list, so a name matches ignoring case.
	sourceOrganismsExpression = `cast(lower(cast(polymer_entities.metadata -> 'source_organisms' as text)) as jsonb)`
	// uniProtMappingsExpression lowercases the mappings, as accessions keep the case their source gave.
	uniProtMappingsExpression = `cast(lower(cast(polymer_entities.metadata -> 'uniprot_mappings' as text)) as jsonb)`
	// entrySpaceGroupExpression drops case and spaces, so "P212121" matches "P 21 21 21".
	entrySpaceGroupExpression = `lower(replace(entry_revisions.metadata ->> 'space_group', ' ', ''))`
	// entryCrystalsExpression is the entry's crystals as a JSON array, empty when it lists none.
	entryCrystalsExpression = `(case when jsonb_typeof(entry_revisions.metadata #> '{crystallography,crystals}') = 'array' ` +
		`then entry_revisions.metadata #> '{crystallography,crystals}' else cast('[]' as jsonb) end)`
	// modelAltlocFractionExpression is null when the fraction is missing or not a number.
	modelAltlocFractionExpression = `(case when jsonb_typeof(model_revisions.metadata -> 'altloc_fraction') = 'number' ` +
		`then cast(model_revisions.metadata ->> 'altloc_fraction' as numeric) end)`
	// modelAuthorsExpression lowercases the author list, so a name matches ignoring case.
	modelAuthorsExpression = `cast(lower(cast(model_revisions.metadata -> 'authors' as text)) as jsonb)`
	// entryReleaseDateExpression is YYYY-MM-DD text, which orders as the dates do.
	entryReleaseDateExpression        = `(entry_revisions.metadata #>> '{archive_annotations,release_date}')`
	entryClassificationExpression     = `lower(entry_revisions.metadata #>> '{archive_annotations,classification}')`
	entryOligomericStateExpression    = `lower(entry_revisions.metadata #>> '{archive_annotations,oligomeric_state}')`
	entryPolymerEntityTypesExpression = `lower(entry_revisions.metadata #>> '{archive_annotations,polymer_entity_types}')`
	// entryMolecularWeightExpression is null when the weight is missing or not a number.
	entryMolecularWeightExpression = `(case when jsonb_typeof(entry_revisions.metadata #> '{archive_annotations,molecular_weight_kda}') = 'number' ` +
		`then cast(entry_revisions.metadata #>> '{archive_annotations,molecular_weight_kda}' as numeric) end)`
	// hostOrganismsExpression and pfamDomainsExpression lowercase their lists, as
	// sourceOrganismsExpression does.
	hostOrganismsExpression   = `cast(lower(cast(polymer_entities.metadata -> 'host_organisms' as text)) as jsonb)`
	pfamDomainsExpression     = `cast(lower(cast(polymer_entities.metadata -> 'pfam_domains' as text)) as jsonb)`
	taxonomyLineageExpression = `(polymer_entities.metadata -> 'taxonomy_lineage_ids')`
	enzymeClassesExpression   = `(polymer_entities.metadata -> 'enzyme_classes')`
)

var taxonomyIDPattern = regexp.MustCompile(`^[0-9]+$`)

// readsEntryRevision reports whether a condition reads the active entry_revisions row: the entry
// and polymer entity filters. The flagged filter finds the active entry revision on its own.
func (search ModelSearch) readsEntryRevision() bool {
	return len(search.Methods) > 0 || search.ResolutionMin != nil || search.ResolutionMax != nil ||
		len(search.LigandsOrCofactors) > 0 || len(search.Organisms) > 0 || len(search.UniProtAccessions) > 0 ||
		search.HasRelatedDatasets != nil || len(search.RelatedDatasetRelations) > 0 || search.RelatedDatasetRelationUnstated ||
		len(search.SpaceGroups) > 0 || search.CollectionTemperatureMin != nil || search.CollectionTemperatureMax != nil ||
		search.GrowthPHMin != nil || search.GrowthPHMax != nil ||
		search.ReleaseDateMin != nil || search.ReleaseDateMax != nil || len(search.Classifications) > 0 ||
		len(search.PolymerEntityTypes) > 0 || len(search.OligomericStates) > 0 ||
		search.MolecularWeightMin != nil || search.MolecularWeightMax != nil || len(search.HostOrganisms) > 0 ||
		len(search.TaxonIDs) > 0 || len(search.PfamAccessions) > 0 || len(search.EnzymeClasses) > 0
}

// searchShape says how a query uses the search conditions. A condition that can be written two
// ways is written for that use: what is fast for one is slow for the other.
type searchShape int

const (
	// searchAsSet: the query gathers every match (a count, a page of a search with few matches,
	// a frozen selection), so a condition that finds its matching files once and joins them is
	// fastest.
	searchAsSet searchShape = iota + 1
	// searchWalked: the query walks models in list order and stops at a page (a search with many
	// matches), so a condition checks each model it passes, through an index.
	searchWalked
)

// modelSearchConditions turns the search into SQL conditions on model_revisions, models and the
// left-joined active entry_revisions row, written for shape, adding their arguments to args.
func modelSearchConditions(search ModelSearch, shape searchShape, args map[string]any) ([]string, error) {
	builders := []func(ModelSearch, map[string]any) ([]string, error){
		entrySearchConditions,
		crystalSearchConditions,
		archiveAnnotationSearchConditions,
		polymerEntitySearchConditions,
		polymerEntityAnnotationSearchConditions,
		modelMetadataSearchConditions,
		modelFileSearchConditions,
		func(search ModelSearch, args map[string]any) ([]string, error) {
			return proteinChainSearchConditions(search, shape, args)
		},
		func(search ModelSearch, args map[string]any) ([]string, error) {
			return residueSearchConditions(search, shape, args)
		},
		metricSearchConditions,
		refinementSoftwareSearchConditions,
		reviewFlagSearchConditions,
		removedEntrySearchConditions,
	}
	conditions := make([]string, 0)
	for _, build := range builders {
		built, err := build(search, args)
		if err != nil {
			return nil, err
		}
		conditions = append(conditions, built...)
	}
	return conditions, nil
}

// removedEntrySearchConditions leaves out the models of entries the PDB removed, as the search's
// exclusion asks.
func removedEntrySearchConditions(search ModelSearch, args map[string]any) ([]string, error) {
	if search.ExcludeRemovedEntries == nil {
		return nil, nil
	}
	return []string{removedEntryExclusionCondition(
		"models.entry_id", *search.ExcludeRemovedEntries, "search_removed_entry_", args)}, nil
}

func entrySearchConditions(search ModelSearch, args map[string]any) ([]string, error) {
	conditions := make([]string, 0)
	if len(search.Methods) > 0 {
		methods := make([]string, 0, len(search.Methods))
		for _, method := range search.Methods {
			methods = append(methods, strings.ToLower(strings.TrimSpace(method)))
		}
		conditions = append(conditions,
			"lower(entry_revisions.metadata ->> 'method') = any(cast(:search_methods as text[]))")
		args["search_methods"] = pq.StringArray(methods)
	}
	for _, bound := range []struct {
		name     string
		value    *float64
		operator string
	}{
		{name: "search_resolution_min", value: search.ResolutionMin, operator: ">="},
		{name: "search_resolution_max", value: search.ResolutionMax, operator: "<="},
	} {
		if bound.value == nil {
			continue
		}
		if err := checkFinite("resolution bound", *bound.value); err != nil {
			return nil, err
		}
		conditions = append(conditions, fmt.Sprintf("%s %s :%s", entryResolutionExpression, bound.operator, bound.name))
		args[bound.name] = *bound.value
	}
	if len(search.LigandsOrCofactors) > 0 {
		// One filter matches either curated list (researcher question 6).
		alternatives := make([]string, 0, 2*len(search.LigandsOrCofactors))
		for index, compound := range search.LigandsOrCofactors {
			name := fmt.Sprintf("search_ligand_or_cofactor_%d", index)
			value, err := jsonArrayOf(strings.ToLower(strings.TrimSpace(compound)))
			if err != nil {
				return nil, fmt.Errorf("encode ligand or cofactor filter: %w", err)
			}
			args[name] = value
			alternatives = append(alternatives,
				fmt.Sprintf("%s @> cast(:%s as jsonb)", entryLigandsExpression, name),
				fmt.Sprintf("%s @> cast(:%s as jsonb)", entryCofactorsExpression, name))
		}
		conditions = append(conditions, "("+strings.Join(alternatives, " or ")+")")
	}
	return append(conditions, relatedDatasetSearchConditions(search, args)...), nil
}

// relatedDatasetSearchConditions reads the related datasets of the model's active entry revision.
func relatedDatasetSearchConditions(search ModelSearch, args map[string]any) []string {
	conditions := make([]string, 0, 2)
	if search.HasRelatedDatasets != nil {
		operator := "="
		if *search.HasRelatedDatasets {
			operator = ">"
		}
		conditions = append(conditions,
			fmt.Sprintf("jsonb_array_length(%s) %s 0", entryRelatedDatasetsExpression, operator))
	}
	if len(search.RelatedDatasetRelations) == 0 && !search.RelatedDatasetRelationUnstated {
		return conditions
	}
	alternatives := make([]string, 0, 2)
	if len(search.RelatedDatasetRelations) > 0 {
		relations := make([]string, 0, len(search.RelatedDatasetRelations))
		for _, relation := range search.RelatedDatasetRelations {
			relations = append(relations, string(relation))
		}
		args["search_related_dataset_relations"] = pq.StringArray(relations)
		alternatives = append(alternatives,
			"related_dataset ->> 'relation' = any(cast(:search_related_dataset_relations as text[]))")
	}
	if search.RelatedDatasetRelationUnstated {
		alternatives = append(alternatives, "related_dataset ->> 'relation' is null")
	}
	return append(conditions, fmt.Sprintf(
		"exists (select 1 from jsonb_array_elements(%s) as related_dataset where %s)",
		entryRelatedDatasetsExpression, strings.Join(alternatives, " or ")))
}

// crystalSearchConditions reads the space group and the crystals of the model's active entry
// revision. A range reads each crystal of the entry: entry metadata is small (it holds no residue
// data), and a range over the elements of an array has no index to use.
func crystalSearchConditions(search ModelSearch, args map[string]any) ([]string, error) {
	conditions := make([]string, 0)
	if len(search.SpaceGroups) > 0 {
		spaceGroups := make([]string, 0, len(search.SpaceGroups))
		for _, spaceGroup := range search.SpaceGroups {
			spaceGroups = append(spaceGroups, normalizedSpaceGroup(spaceGroup))
		}
		conditions = append(conditions, entrySpaceGroupExpression+" = any(cast(:search_space_groups as text[]))")
		args["search_space_groups"] = pq.StringArray(spaceGroups)
	}
	temperature, err := jsonNumberWithin("search_diffraction -> 'temperature_kelvin'", "collection temperature",
		"search_collection_temperature", search.CollectionTemperatureMin, search.CollectionTemperatureMax, args)
	if err != nil {
		return nil, err
	}
	if temperature != "" {
		conditions = append(conditions, `exists (select 1
		from jsonb_array_elements(`+entryCrystalsExpression+`) as search_crystal
		cross join lateral jsonb_array_elements(case when jsonb_typeof(search_crystal -> 'diffractions') = 'array'
			then search_crystal -> 'diffractions' else cast('[]' as jsonb) end) as search_diffraction
		where `+temperature+`)`)
	}
	growthPH, err := jsonNumberWithin("search_crystal #> '{growth,ph}'", "growth pH",
		"search_growth_ph", search.GrowthPHMin, search.GrowthPHMax, args)
	if err != nil {
		return nil, err
	}
	if growthPH != "" {
		conditions = append(conditions, `exists (select 1
		from jsonb_array_elements(`+entryCrystalsExpression+`) as search_crystal
		where `+growthPH+`)`)
	}
	return conditions, nil
}

// jsonNumberWithin is the condition that the JSON value is a number within the inclusive bounds,
// adding the bounds to args as <argPrefix>_min and <argPrefix>_max. It is empty without a bound.
// A value that is missing or not a number is null, so it is within no bound.
func jsonNumberWithin(value, what, argPrefix string, minimum, maximum *float64, args map[string]any) (string, error) {
	number := "(case when jsonb_typeof(" + value + ") = 'number' then cast(" + value + " as numeric) end)"
	within := make([]string, 0, 2)
	for _, bound := range []struct {
		name     string
		value    *float64
		operator string
	}{
		{name: argPrefix + "_min", value: minimum, operator: ">="},
		{name: argPrefix + "_max", value: maximum, operator: "<="},
	} {
		if bound.value == nil {
			continue
		}
		if err := checkFinite(what+" bound", *bound.value); err != nil {
			return "", err
		}
		within = append(within, fmt.Sprintf("%s %s :%s", number, bound.operator, bound.name))
		args[bound.name] = *bound.value
	}
	return strings.Join(within, " and "), nil
}

// normalizedSpaceGroup is a space group symbol as entrySpaceGroupExpression compares it: lower
// case, without white space.
func normalizedSpaceGroup(value string) string {
	return strings.ToLower(strings.Join(strings.Fields(value), ""))
}

// archiveAnnotationSearchConditions reads the archive annotations of the model's active entry
// revision. An entry without the annotation asked for never matches.
func archiveAnnotationSearchConditions(search ModelSearch, args map[string]any) ([]string, error) {
	conditions := make([]string, 0)
	for _, bound := range []struct {
		name     string
		value    *string
		operator string
	}{
		{name: "search_release_date_min", value: search.ReleaseDateMin, operator: ">="},
		{name: "search_release_date_max", value: search.ReleaseDateMax, operator: "<="},
	} {
		if bound.value == nil {
			continue
		}
		day, err := time.Parse(time.DateOnly, strings.TrimSpace(*bound.value))
		if err != nil {
			return nil, fmt.Errorf("release date bound %q is not a YYYY-MM-DD date: %w", *bound.value, ErrInvalidModelSearch)
		}
		conditions = append(conditions, fmt.Sprintf("%s %s :%s", entryReleaseDateExpression, bound.operator, bound.name))
		args[bound.name] = day.Format(time.DateOnly)
	}
	for _, list := range []struct {
		name       string
		expression string
		values     []string
	}{
		{name: "search_classifications", expression: entryClassificationExpression, values: search.Classifications},
		{name: "search_polymer_entity_types", expression: entryPolymerEntityTypesExpression, values: search.PolymerEntityTypes},
		{name: "search_oligomeric_states", expression: entryOligomericStateExpression, values: search.OligomericStates},
	} {
		if len(list.values) == 0 {
			continue
		}
		values := make([]string, 0, len(list.values))
		for _, value := range list.values {
			values = append(values, strings.ToLower(strings.TrimSpace(value)))
		}
		conditions = append(conditions, fmt.Sprintf("%s = any(cast(:%s as text[]))", list.expression, list.name))
		args[list.name] = pq.StringArray(values)
	}
	for _, bound := range []struct {
		name     string
		value    *float64
		operator string
	}{
		{name: "search_molecular_weight_min", value: search.MolecularWeightMin, operator: ">="},
		{name: "search_molecular_weight_max", value: search.MolecularWeightMax, operator: "<="},
	} {
		if bound.value == nil {
			continue
		}
		if err := checkFinite("molecular weight bound", *bound.value); err != nil {
			return nil, err
		}
		conditions = append(conditions, fmt.Sprintf("%s %s :%s", entryMolecularWeightExpression, bound.operator, bound.name))
		args[bound.name] = *bound.value
	}
	return conditions, nil
}

// polymerEntityAnnotationSearchConditions reads what the archive annotates the polymer entities
// of the model's active entry revision with. Each filter is met by one entity; different filters
// may be met by different entities of the entry, as the organism and UniProt filters are.
func polymerEntityAnnotationSearchConditions(search ModelSearch, args map[string]any) ([]string, error) {
	conditions := make([]string, 0)
	if len(search.HostOrganisms) > 0 {
		alternatives := make([]string, 0, len(search.HostOrganisms))
		for index, organism := range search.HostOrganisms {
			name := fmt.Sprintf("search_host_organism_%d", index)
			value, err := organismContainment(organism)
			if err != nil {
				return nil, err
			}
			args[name] = value
			alternatives = append(alternatives, fmt.Sprintf("%s @> cast(:%s as jsonb)", hostOrganismsExpression, name))
		}
		conditions = append(conditions, entryPolymerEntityExists(strings.Join(alternatives, " or ")))
	}
	if len(search.TaxonIDs) > 0 {
		alternatives := make([]string, 0, len(search.TaxonIDs))
		for index, taxonID := range search.TaxonIDs {
			if taxonID < 1 {
				return nil, fmt.Errorf("taxon filter %d: NCBI taxonomy IDs start at 1: %w", taxonID, ErrInvalidModelSearch)
			}
			name := fmt.Sprintf("search_taxon_%d", index)
			args[name] = fmt.Sprintf("[%d]", taxonID)
			alternatives = append(alternatives, fmt.Sprintf("%s @> cast(:%s as jsonb)", taxonomyLineageExpression, name))
		}
		conditions = append(conditions, entryPolymerEntityExists(strings.Join(alternatives, " or ")))
	}
	if len(search.PfamAccessions) > 0 {
		alternatives := make([]string, 0, len(search.PfamAccessions))
		for index, accession := range search.PfamAccessions {
			name := fmt.Sprintf("search_pfam_%d", index)
			value, err := json.Marshal([]map[string]string{{"accession": strings.ToLower(strings.TrimSpace(accession))}})
			if err != nil {
				return nil, fmt.Errorf("encode Pfam filter: %w", err)
			}
			args[name] = string(value)
			alternatives = append(alternatives, fmt.Sprintf("%s @> cast(:%s as jsonb)", pfamDomainsExpression, name))
		}
		conditions = append(conditions, entryPolymerEntityExists(strings.Join(alternatives, " or ")))
	}
	if len(search.EnzymeClasses) > 0 {
		alternatives := make([]string, 0, len(search.EnzymeClasses))
		for index, enzymeClass := range search.EnzymeClasses {
			name := fmt.Sprintf("search_enzyme_class_%d", index)
			value, err := jsonArrayOf(normalizedEnzymeClass(enzymeClass))
			if err != nil {
				return nil, fmt.Errorf("encode enzyme class filter: %w", err)
			}
			args[name] = value
			alternatives = append(alternatives, fmt.Sprintf("%s @> cast(:%s as jsonb)", enzymeClassesExpression, name))
		}
		conditions = append(conditions, entryPolymerEntityExists(strings.Join(alternatives, " or ")))
	}
	return conditions, nil
}

// normalizedEnzymeClass is an EC number or class as enzyme_classes lists it: without the "EC"
// prefix and without the dashes that stand for unassigned levels, so "EC 3.4.-.-" is "3.4".
func normalizedEnzymeClass(value string) string {
	value = strings.TrimSpace(value)
	if len(value) >= 2 && strings.EqualFold(value[:2], "ec") {
		value = strings.TrimLeft(value[2:], ": ")
	}
	parts := strings.Split(value, ".")
	for len(parts) > 0 && (parts[len(parts)-1] == "-" || parts[len(parts)-1] == "") {
		parts = parts[:len(parts)-1]
	}
	return strings.Join(parts, ".")
}

func polymerEntitySearchConditions(search ModelSearch, args map[string]any) ([]string, error) {
	conditions := make([]string, 0)
	if len(search.Organisms) > 0 {
		alternatives := make([]string, 0, len(search.Organisms))
		for index, organism := range search.Organisms {
			name := fmt.Sprintf("search_organism_%d", index)
			value, err := organismContainment(organism)
			if err != nil {
				return nil, err
			}
			args[name] = value
			alternatives = append(alternatives, fmt.Sprintf("%s @> cast(:%s as jsonb)", sourceOrganismsExpression, name))
		}
		conditions = append(conditions, entryPolymerEntityExists(strings.Join(alternatives, " or ")))
	}
	if len(search.UniProtAccessions) > 0 {
		alternatives := make([]string, 0, len(search.UniProtAccessions))
		for index, accession := range search.UniProtAccessions {
			name := fmt.Sprintf("search_uniprot_%d", index)
			value, err := json.Marshal([]map[string]string{{"accession": strings.ToLower(strings.TrimSpace(accession))}})
			if err != nil {
				return nil, fmt.Errorf("encode UniProt filter: %w", err)
			}
			args[name] = string(value)
			alternatives = append(alternatives, fmt.Sprintf("%s @> cast(:%s as jsonb)", uniProtMappingsExpression, name))
		}
		conditions = append(conditions, entryPolymerEntityExists(strings.Join(alternatives, " or ")))
	}
	return conditions, nil
}

// entryPolymerEntityExists matches when a polymer entity of the active entry revision meets condition.
func entryPolymerEntityExists(condition string) string {
	return `exists (select 1
		from entry_revision_polymer_entities search_entity_link
		join polymer_entities on polymer_entities.id = search_entity_link.polymer_entity_id
		where search_entity_link.entry_revision_id = entry_revisions.id
		  and (` + condition + `))`
}

// organismContainment is the JSON a lowercased source_organisms list contains when it has the
// organism: by NCBI taxonomy ID for digits, else by scientific name.
func organismContainment(organism string) (string, error) {
	value := strings.ToLower(strings.TrimSpace(organism))
	var containment any = []map[string]string{{"scientific_name": value}}
	if taxonomyIDPattern.MatchString(value) {
		taxonomyID := strings.TrimLeft(value, "0")
		if taxonomyID == "" {
			return "", fmt.Errorf("organism filter %q: NCBI taxonomy IDs start at 1: %w", organism, ErrInvalidModelSearch)
		}
		containment = []map[string]json.Number{{"ncbi_taxonomy_id": json.Number(taxonomyID)}}
	}
	data, err := json.Marshal(containment)
	if err != nil {
		return "", fmt.Errorf("encode organism filter: %w", err)
	}
	return string(data), nil
}

// modelTypeCondition matches the model types, adding their arguments to args. One type is an
// equality, so model_revisions_active_model_type_idx, ordered by created_at and id within a type,
// hands a list page its rows in list order. With = any(...) Postgres cannot rely on that order: on
// a copy of production's catalog (30 Nov), page 2 of model_type=Deposited read and sorted all
// 73,000 Deposited models (3.7 s); as an equality it takes 2 ms.
func modelTypeCondition(values []string, args map[string]any) string {
	if len(values) == 1 {
		args["search_model_type"] = values[0]
		return modelTypeExpression + " = :search_model_type"
	}
	args["search_model_types"] = pq.StringArray(values)
	return modelTypeExpression + " = any(cast(:search_model_types as text[]))"
}

func modelMetadataSearchConditions(search ModelSearch, args map[string]any) ([]string, error) {
	conditions := make([]string, 0)
	if len(search.ModelTypes) > 0 {
		values, err := validatedStrings(search.ModelTypes)
		if err != nil {
			return nil, err
		}
		conditions = append(conditions, modelTypeCondition(values, args))
	}
	if len(search.Purposes) > 0 {
		values, err := validatedStrings(search.Purposes)
		if err != nil {
			return nil, err
		}
		conditions = append(conditions, modelPurposeExpression+" = any(cast(:search_purposes as text[]))")
		args["search_purposes"] = pq.StringArray(values)
	}
	if len(search.Sources) > 0 {
		condition, err := modelSourceCondition(search.Sources)
		if err != nil {
			return nil, err
		}
		if condition != "" {
			conditions = append(conditions, condition)
		}
	}
	if len(search.PDBIDs) > 0 {
		conditions = append(conditions, modelPDBIDCondition)
		args["search_pdb_ids"] = pq.StringArray(normalizedPDBIDs(search.PDBIDs))
	}
	for _, bound := range []struct {
		name     string
		value    *float64
		operator string
	}{
		{name: "search_altloc_fraction_min", value: search.AltlocFractionMin, operator: ">="},
		{name: "search_altloc_fraction_max", value: search.AltlocFractionMax, operator: "<="},
	} {
		if bound.value == nil {
			continue
		}
		if err := checkFinite("altloc fraction bound", *bound.value); err != nil {
			return nil, err
		}
		conditions = append(conditions, fmt.Sprintf("%s %s :%s", modelAltlocFractionExpression, bound.operator, bound.name))
		args[bound.name] = *bound.value
	}
	if len(search.Authors) > 0 {
		alternatives := make([]string, 0, len(search.Authors))
		for index, author := range search.Authors {
			name := fmt.Sprintf("search_author_%d", index)
			value, err := jsonArrayOf(strings.ToLower(strings.TrimSpace(author)))
			if err != nil {
				return nil, fmt.Errorf("encode author filter: %w", err)
			}
			args[name] = value
			alternatives = append(alternatives, fmt.Sprintf("%s @> cast(:%s as jsonb)", modelAuthorsExpression, name))
		}
		conditions = append(conditions, "("+strings.Join(alternatives, " or ")+")")
	}
	return conditions, nil
}

// modelPDBIDExpression and the "is not null" below are written like the partial index
// model_revisions_active_pdb_ref_idx (V20261105120200), which serves the pdb_id filter: the search
// reads active model revisions only.
const (
	modelPDBIDExpression = `upper(model_revisions.metadata #>> '{external_refs,pdb}')`
	modelPDBIDCondition  = `(model_revisions.metadata #>> '{external_refs,pdb}' is not null
		and ` + modelPDBIDExpression + ` = any(cast(:search_pdb_ids as text[])))`
)

// modelSourceCondition matches models from any of sources; asking for both sources is no filter.
func modelSourceCondition(sources []models.ModelSearchSource) (string, error) {
	archive, deposit := false, false
	for _, source := range sources {
		switch source {
		case models.ModelSearchSourcePDBArchive:
			archive = true
		case models.ModelSearchSourceDynamicPDBDeposit:
			deposit = true
		default:
			return "", fmt.Errorf("model source %q: %w", source, ErrInvalidModelSearch)
		}
	}
	switch {
	case archive && deposit:
		return "", nil
	case archive:
		return archiveModelExpression, nil
	default:
		return "not " + archiveModelExpression, nil
	}
}

func modelFileSearchConditions(search ModelSearch, args map[string]any) ([]string, error) {
	conditions := make([]string, 0)
	if len(search.DataLevels) > 0 {
		levels, err := validatedStrings(search.DataLevels)
		if err != nil {
			return nil, err
		}
		conditions = append(conditions, dataLevelCondition)
		args["search_data_levels"] = pq.StringArray(levels)
	}
	if search.ExcludeCompoundsNeedingReview && len(search.Compounds) == 0 {
		return nil, fmt.Errorf("excluding compounds that need review needs a compound filter: %w", ErrInvalidModelSearch)
	}
	if len(search.Compounds) > 0 {
		compounds := make([]string, 0, len(search.Compounds))
		for _, compound := range search.Compounds {
			compounds = append(compounds, normalizedCompoundID(compound))
		}
		condition := compoundCondition
		if search.ExcludeCompoundsNeedingReview {
			condition = confirmedCompoundCondition
		}
		conditions = append(conditions, condition)
		args["search_compounds"] = pq.StringArray(compounds)
	}
	return conditions, nil
}

// dataLevelCondition counts the files attached to the model revision, its primary file included
// (researcher question 5). Entry files, such as the entry's FASTA (L0), do not count.
const dataLevelCondition = `(exists (select 1
		from artifacts search_primary_file
		where search_primary_file.id = model_revisions.primary_artifact_id
		  and search_primary_file.level = any(cast(:search_data_levels as text[])))
	or exists (select 1
		from model_revision_artifacts search_file_link
		join artifacts search_file on search_file.id = search_file_link.artifact_id
		where search_file_link.model_revision_id = model_revisions.id
		  and search_file.level = any(cast(:search_data_levels as text[]))))`

// compoundCondition matches a compound the model-compounds job read from the model's coordinate
// file. Records marked needs_review still match (researcher question 6); the response lists them.
// A file without a done set has no records, so it never matches.
const compoundCondition = `exists (select 1
		from modeled_compound_sets search_compound_set
		join modeled_compound_records search_compound on search_compound.artifact_id = search_compound_set.artifact_id
		where search_compound_set.artifact_id = model_revisions.primary_artifact_id
		  and search_compound_set.status = 'done'
		  and search_compound.ccd_id = any(cast(:search_compounds as text[])))`

// confirmedCompoundCondition is compoundCondition counting only copies the reader did not mark
// needs_review: the user's option to leave those out (researcher question 6). A file with both
// kinds of copies of a compound still matches; a file not read yet still never does.
const confirmedCompoundCondition = `exists (select 1
		from modeled_compound_sets search_compound_set
		join modeled_compound_records search_compound on search_compound.artifact_id = search_compound_set.artifact_id
		where search_compound_set.artifact_id = model_revisions.primary_artifact_id
		  and search_compound_set.status = 'done'
		  and search_compound.ccd_id = any(cast(:search_compounds as text[]))
		  and not search_compound.needs_review)`

// proteinChainSearchConditions counts the protein chains of the model's coordinate file, as the
// coordinate-index job stored them (S2). A file the job has not read has no chains, so it never
// matches; a file queued for a new read keeps the chains of its last read until the new read
// replaces them. See proteinChainCondition for the two ways the condition is written.
func proteinChainSearchConditions(search ModelSearch, shape searchShape, args map[string]any) ([]string, error) {
	filter := search.ProteinChains
	if filter == nil {
		return nil, nil
	}
	if filter.MinChains < 1 {
		return nil, fmt.Errorf("protein chain count %d is less than 1: %w", filter.MinChains, ErrInvalidModelSearch)
	}
	var withinBounds []string
	for _, bound := range []struct {
		value    *int
		operator string
		arg      string
	}{
		{filter.MinLength, ">=", "search_protein_chain_length_min"},
		{filter.MaxLength, "<=", "search_protein_chain_length_max"},
	} {
		if bound.value == nil {
			continue
		}
		if *bound.value < 1 {
			return nil, fmt.Errorf("protein chain length %d is less than 1: %w", *bound.value, ErrInvalidModelSearch)
		}
		// bigint: a bound past the integer column's range would otherwise fail to bind.
		withinBounds = append(withinBounds, fmt.Sprintf("search_chain.deposited_length %s cast(:%s as bigint)", bound.operator, bound.arg))
		args[bound.arg] = *bound.value
	}
	if filter.MinLength != nil && filter.MaxLength != nil && *filter.MinLength > *filter.MaxLength {
		return nil, fmt.Errorf("protein chain length range %d to %d is empty: %w",
			*filter.MinLength, *filter.MaxLength, ErrInvalidModelSearch)
	}
	args["search_protein_chains_min"] = filter.MinChains
	var chainsOfFile, enoughChains string
	switch filter.Mode {
	case ProteinChainsAtLeast:
		chainsOfFile = strings.Join(append([]string{"search_chain.protein"}, withinBounds...), " and ")
		enoughChains = "count(*) >= :search_protein_chains_min"
	case ProteinChainsEvery:
		if len(withinBounds) == 0 {
			return nil, fmt.Errorf("protein chain mode %s needs a length bound: %w", filter.Mode, ErrInvalidModelSearch)
		}
		// A chain of unknown length makes the bound null, so the filtered count leaves it out and
		// the file does not match.
		chainsOfFile = "search_chain.protein"
		enoughChains = "count(*) >= :search_protein_chains_min and count(*) filter (where " +
			strings.Join(withinBounds, " and ") + ") = count(*)"
	default:
		return nil, fmt.Errorf("unknown protein chain mode %q: %w", filter.Mode, ErrInvalidModelSearch)
	}
	condition, err := proteinChainCondition(shape, chainsOfFile, enoughChains)
	if err != nil {
		return nil, err
	}
	return []string{condition}, nil
}

// proteinChainCondition matches a model whose coordinate file has protein chains satisfying
// enoughChains among its chains satisfying chainsOfFile, written for shape:
//   - searchAsSet finds the matching files once (grouped over the chain table; the length index
//     serves a bounded at_least search) and joins them. On a copy of production's catalog (30 Nov)
//     a count of protein_chains_min=5 takes 0.5 s this way and 1.1 s checking each model.
//   - searchWalked checks each model it passes through the chain table's primary key, so a page
//     of a broad search stops after its rows. Joined as a set, the planner instead walked the
//     models and rescanned the whole list of matching files for each one: on the same copy, a
//     page of protein_chains_min=2 took 2.7 s that way and takes 5 ms this way.
func proteinChainCondition(shape searchShape, chainsOfFile, enoughChains string) (string, error) {
	switch shape {
	case searchAsSet:
		return `model_revisions.primary_artifact_id in (select search_chain.artifact_id
			from coordinate_index_chains search_chain
			where ` + chainsOfFile + `
			group by search_chain.artifact_id
			having ` + enoughChains + `)`, nil
	case searchWalked:
		// An aggregate over no chains still gives one row, with a count of 0, so a file with no
		// matching chains fails the having clause as it fails the grouped one.
		return `exists (select 1
			from coordinate_index_chains search_chain
			where search_chain.artifact_id = model_revisions.primary_artifact_id
			  and ` + chainsOfFile + `
			having ` + enoughChains + `)`, nil
	default:
		return "", fmt.Errorf("unknown search shape %d", shape)
	}
}

// residueSearchConditions matches the model's coordinate file by its conformer counts (S3): residues
// of the given types with at least the given conformers, at least the given number of them, added
// up over the types. The covering index on (residue_type, conformer_count, artifact_id) serves the
// subquery. Ensembles never match (researchers' item 1): the job stores no counts for a file with
// more than one model or the file of an Ensemble, and a revision that is an Ensemble or has
// member_count is left out here too, since a review decision can make a model an Ensemble after its
// file was counted. A file the job has not read with counts has none, so it never matches. See
// residueCondition for the two ways the condition is written.
func residueSearchConditions(search ModelSearch, shape searchShape, args map[string]any) ([]string, error) {
	filter := search.Residues
	if filter == nil {
		return nil, nil
	}
	if len(filter.Types) == 0 {
		return nil, fmt.Errorf("residue filter without a residue type: %w", ErrInvalidModelSearch)
	}
	if filter.MinConformers < 1 || filter.MinConformers > MaxResidueConformers {
		return nil, fmt.Errorf("residue conformer count %d is not within 1 to %d: %w",
			filter.MinConformers, MaxResidueConformers, ErrInvalidModelSearch)
	}
	if filter.MinResidues < 1 {
		return nil, fmt.Errorf("residue count %d is less than 1: %w", filter.MinResidues, ErrInvalidModelSearch)
	}
	types := make([]string, 0, len(filter.Types))
	for _, residueType := range filter.Types {
		types = append(types, normalizedCompoundID(residueType))
	}
	args["search_residue_types"] = pq.StringArray(types)
	args["search_residue_conformers_min"] = filter.MinConformers
	args["search_residues_min"] = filter.MinResidues
	condition, err := residueCondition(shape)
	if err != nil {
		return nil, err
	}
	return []string{condition, notEnsembleCondition}, nil
}

// residueCountsOfFile are the count rows a residue search adds up: the given types with enough
// conformers.
const residueCountsOfFile = `search_residues.residue_type = any(cast(:search_residue_types as text[]))
		  and search_residues.conformer_count >= :search_residue_conformers_min`

// residueCondition matches a model whose coordinate file has enough residues of the searched types
// with enough conformers, written for shape:
//   - searchAsSet finds the matching files once (the covering index on (residue_type,
//     conformer_count, artifact_id) serves it) and looks their models up by primary_artifact_id.
//     As an array rather than an "in" subquery: the planner cannot estimate how many files pass
//     the having clause, and for an "in" it read the metadata of every Deposited (or every
//     active) model revision to test the model type and the Ensemble rule. On a copy of
//     production's catalog with synthetic counts (30 Nov), the capped count of
//     model_type=Deposited&residue_type=LYS&residue_conformers_min=2 took 3.6 s that way and
//     0.85 s this way; a search with 1,860 matches took 1.2 s for its count and 1.2 s for its
//     page, and 0.03 s each this way.
//   - searchWalked checks each model it passes through the counts' primary key (artifact_id,
//     residue_type, conformer_count), so a page of a search with many matches stops after its
//     rows. Joined as a set, the planner instead read every model revision to order them: a page
//     of example 1 took 2.2 s that way (I12, 23 Nov); on the same copy, pages take 3 to 9 ms this
//     way.
func residueCondition(shape searchShape) (string, error) {
	switch shape {
	case searchAsSet:
		return `model_revisions.primary_artifact_id = any(array(select search_residues.artifact_id
		from coordinate_index_residue_counts search_residues
		where ` + residueCountsOfFile + `
		group by search_residues.artifact_id
		having sum(search_residues.residues) >= :search_residues_min))`, nil
	case searchWalked:
		// An aggregate over no rows still gives one row, with a null sum, so a file with no
		// matching counts fails the having clause as it fails the grouped one.
		return `exists (select 1
		from coordinate_index_residue_counts search_residues
		where search_residues.artifact_id = model_revisions.primary_artifact_id
		  and ` + residueCountsOfFile + `
		having sum(search_residues.residues) >= :search_residues_min)`, nil
	default:
		return "", fmt.Errorf("unknown search shape %d", shape)
	}
}

// notEnsembleCondition leaves out a revision that is an Ensemble or has member_count, which
// validation allows only on Ensembles.
const notEnsembleCondition = `coalesce(model_revisions.metadata ->> 'model_type', '') <> 'Ensemble'
	and jsonb_typeof(model_revisions.metadata -> 'member_count') is distinct from 'number'`

// metricSearchConditions matches metric values by the metric's own key, as model responses list
// them. A revision whose duplicate values of one key are quarantined (model_revision_metrics.metric_key
// '<key>#duplicate#<metric id>') shows every one of them, so any of them may satisfy a bound and the
// metric is not missing.
func metricSearchConditions(search ModelSearch, args map[string]any) ([]string, error) {
	conditions := make([]string, 0)
	seen := make(map[models.MetricKey]bool, len(search.MetricBounds))
	for index, bound := range search.MetricBounds {
		if err := bound.Key.Validate(); err != nil {
			return nil, fmt.Errorf("metric bound: %w: %w", ErrInvalidModelSearch, err)
		}
		if seen[bound.Key] {
			return nil, fmt.Errorf("metric %s is bounded twice: %w", bound.Key, ErrInvalidModelSearch)
		}
		seen[bound.Key] = true
		if bound.Min == nil && bound.Max == nil {
			continue
		}
		prefix := fmt.Sprintf("search_metric_%d", index)
		valueConditions := make([]string, 0, 2)
		if bound.Min != nil {
			if err := checkFinite(string(bound.Key)+" minimum", *bound.Min); err != nil {
				return nil, err
			}
			valueConditions = append(valueConditions, fmt.Sprintf("search_metric_value.value >= :%s_min", prefix))
			args[prefix+"_min"] = *bound.Min
		}
		if bound.Max != nil {
			if err := checkFinite(string(bound.Key)+" maximum", *bound.Max); err != nil {
				return nil, err
			}
			valueConditions = append(valueConditions, fmt.Sprintf("search_metric_value.value <= :%s_max", prefix))
			args[prefix+"_max"] = *bound.Max
		}
		args[prefix+"_key"] = string(bound.Key)
		conditions = append(conditions, fmt.Sprintf(`exists (select 1
		from model_revision_metrics search_metric
		join metrics search_metric_value on search_metric_value.id = search_metric.metric_id
		where search_metric.model_revision_id = model_revisions.id
		  and search_metric_value.key = :%s_key
		  and %s)`, prefix, strings.Join(valueConditions, " and ")))
	}
	if len(search.MissingMetrics) > 0 {
		keys, err := validatedStrings(search.MissingMetrics)
		if err != nil {
			return nil, err
		}
		conditions = append(conditions, `exists (select 1
		from unnest(cast(:search_missing_metrics as text[])) as search_missing(metric_key)
		where not exists (select 1
			from model_revision_metrics search_present
			join metrics search_present_value on search_present_value.id = search_present.metric_id
			where search_present.model_revision_id = model_revisions.id
			  and search_present_value.key = search_missing.metric_key))`)
		args["search_missing_metrics"] = pq.StringArray(keys)
	}
	return conditions, nil
}

// refinementSoftwareSearchConditions matches the software an R-factor of the model names. It reads
// the metrics as metricSearchConditions does, so a quarantined duplicate value counts too.
func refinementSoftwareSearchConditions(search ModelSearch, args map[string]any) ([]string, error) {
	if len(search.RefinementSoftware) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(search.RefinementSoftware))
	for _, name := range search.RefinementSoftware {
		names = append(names, strings.ToLower(strings.TrimSpace(name)))
	}
	args["search_refinement_software"] = pq.StringArray(names)
	args["search_refinement_metric_keys"] = pq.StringArray{string(models.MetricKeyRWork), string(models.MetricKeyRFree)}
	return []string{`exists (select 1
		from model_revision_metrics search_refinement
		join metrics search_refinement_value on search_refinement_value.id = search_refinement.metric_id
		where search_refinement.model_revision_id = model_revisions.id
		  and search_refinement_value.key = any(cast(:search_refinement_metric_keys as text[]))
		  and lower(search_refinement_value.software_name) = any(cast(:search_refinement_software as text[])))`}, nil
}

func reviewFlagSearchConditions(search ModelSearch, _ map[string]any) ([]string, error) {
	if search.Flagged == nil {
		return nil, nil
	}
	if *search.Flagged {
		return []string{flaggedModelCondition}, nil
	}
	return []string{"not " + flaggedModelCondition}, nil
}

// flaggedModelCondition matches a model listed by flaggedModelIDsQuery. The planner turns exists
// into a semi join and "not exists" into an anti join, both of which handle any number of flags.
// "not in" would not: once the flagged IDs outgrow work_mem, Postgres rescans the whole list for
// every model (minutes with the 64,000 entry flags the archive re-derivation once opened).
const flaggedModelCondition = `exists (select 1
	from (` + flaggedModelIDsQuery + `) as flagged_models (model_id)
	where flagged_models.model_id = models.id)`

// flaggedModelIDsQuery lists the models whose search result shows an open review flag
// (researcher question 7): a flag on the model, on its active revision, on its entry, or on a
// polymer entity of the entry's active revision. MigrationReviewsRepository.ListOpenForModelRevisions
// lists the same flags for one page of results.
//
// It starts from the open flags (schema_migration_review_open_idx) rather than testing each model:
// flagged models are few, so a capped count of "only flagged" would otherwise read every active
// model before it ends (more than 10 s on production, 10 Nov 2026).
const flaggedModelIDsQuery = `select flagged_model.object_id
	from schema_migration_review flagged_model
	where flagged_model.object_type = 'model' and flagged_model.resolved_at is null
	union all
	select flagged_revision_model.model_id
	from schema_migration_review flagged_revision
	join model_revisions flagged_revision_model
	  on cast(flagged_revision_model.id as text) = flagged_revision.object_id
	 and flagged_revision_model.state = 'active'
	where flagged_revision.object_type = 'model_revision' and flagged_revision.resolved_at is null
	union all
	select flagged_entry_model.id
	from schema_migration_review flagged_entry
	join models flagged_entry_model on flagged_entry_model.entry_id = flagged_entry.object_id
	where flagged_entry.object_type = 'entry' and flagged_entry.resolved_at is null
	union all
	select flagged_entity_model.id
	from schema_migration_review flagged_entity
	join entry_revision_polymer_entities flagged_entity_link
	  on cast(flagged_entity_link.polymer_entity_id as text) = flagged_entity.object_id
	join entry_revisions flagged_entity_revision
	  on flagged_entity_revision.id = flagged_entity_link.entry_revision_id
	 and flagged_entity_revision.state = 'active'
	join models flagged_entity_model on flagged_entity_model.entry_id = flagged_entity_revision.entry_id
	where flagged_entity.object_type = 'polymer_entity' and flagged_entity.resolved_at is null`

// ErrInvalidModelSearch marks a search the database layer refuses, for example an unknown
// vocabulary value or a bound that is not a finite number.
var ErrInvalidModelSearch = errors.New("db: invalid model search")

type validatable interface {
	~string
	Validate() error
}

func validatedStrings[T validatable](values []T) ([]string, error) {
	texts := make([]string, 0, len(values))
	for _, value := range values {
		if err := value.Validate(); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidModelSearch, err)
		}
		texts = append(texts, string(value))
	}
	return texts, nil
}

func checkFinite(what string, value float64) error {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return fmt.Errorf("%s %v is not a finite number: %w", what, value, ErrInvalidModelSearch)
	}
	return nil
}

// normalizedCompoundID is a chemical component ID as stored: trimmed and upper case.
func normalizedCompoundID(value string) string {
	return strings.ToUpper(strings.TrimSpace(value))
}

func jsonArrayOf(value string) (string, error) {
	data, err := json.Marshal([]string{value})
	if err != nil {
		return "", fmt.Errorf("marshal json array: %w", err)
	}
	return string(data), nil
}
