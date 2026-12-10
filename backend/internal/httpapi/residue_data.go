package httpapi

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"dynamic-pdb/backend/internal/db"
	domainmodels "dynamic-pdb/backend/internal/models"
	"dynamic-pdb/backend/internal/residuevalues"
	"dynamic-pdb/lib/cif"
)

// WithResidueDataSources turns on the residue rows Dynamic PDB derives from model files and
// residue_data_sources on the model detail and model revision endpoints
// (residue_data.sources_enabled). Off, residue_data is the revision's own rows, as before, and
// residue_data_sources is left out.
func (s *Server) WithResidueDataSources(enabled bool) *Server {
	s.residueDataSourcesEnabled = enabled
	return s
}

// RCSB's names for the residue values the archive sync copies (lib/archive), returned as the feature
// of an rcsb source.
const (
	rcsbFeatureRSCC             = "RSCC"
	rcsbFeatureOWAB             = "OWAB"
	rcsbFeatureAverageOccupancy = "AVERAGE_OCCUPANCY"
	rcsbFeatureUniProtAlignment = "UniProt alignment"
)

// revisionResidueData is what a model revision returns as residue_data and residue_data_sources.
type revisionResidueData struct {
	rows []ResidueData
	// sources is nil when no field has values, or while residue data sources are off.
	sources *ResidueDataSources
}

// residueDataForRevision builds a model revision's residue_data and residue_data_sources. While
// residue data sources are off, it returns the revision's own rows only. On, a revision with rows of
// its own (the archive sync's, or a person's) returns them, with the source its field_sources
// records, and the conformer counts read from its primary file (ownRowsWithFileConformerCounts). A
// revision without rows returns the rows Dynamic PDB read from its primary file
// (residue_value_sets, producer coordinate_read), with uniprot_position from the entry's Deposited
// model; a file not read yet returns no rows. Either way, conformer counts appear only where the
// residue search has them, from rows of the same read (searchedConformerCountsRead), and the
// per-residue RSCC the model RSCC job computed for the primary file, from data the revision links
// (GetForRevision), replaces RCSB's rscc (withComputedRSCC).
func (s *Server) residueDataForRevision(ctx context.Context, revision domainmodels.ModelRevision) (revisionResidueData, error) {
	if !s.residueDataSourcesEnabled {
		return revisionResidueData{rows: residueDataFromModels(revision.Metadata.ResidueData)}, nil
	}
	data, err := s.revisionRows(ctx, revision)
	if err != nil || revision.PrimaryArtifactID == nil {
		return data, err
	}
	set, err := s.database.ResidueValueSets.GetForRevision(ctx, revision.ID, *revision.PrimaryArtifactID, residuevalues.ProducerRSCC)
	if errors.Is(err, db.ErrResidueValueSetNotFound) {
		return data, nil
	}
	if err != nil {
		return revisionResidueData{}, fmt.Errorf("get the per-residue rscc of the model file: %w", err)
	}
	return withComputedRSCC(data, set)
}

// revisionRows is a revision's own rows, or else its primary file's, with their sources
// (residueDataForRevision).
func (s *Server) revisionRows(ctx context.Context, revision domainmodels.ModelRevision) (revisionResidueData, error) {
	if len(revision.Metadata.ResidueData) > 0 || revision.PrimaryArtifactID == nil {
		own, err := ownResidueData(revision.Metadata.ResidueData, revision.FieldSources)
		if err != nil {
			return revisionResidueData{}, fmt.Errorf("build the revision's own residue data: %w", err)
		}
		return s.ownRowsWithFileConformerCounts(ctx, own, revision)
	}
	set, err := s.database.ResidueValueSets.Get(ctx, *revision.PrimaryArtifactID, residuevalues.ProducerCoordinateRead)
	if errors.Is(err, db.ErrResidueValueSetNotFound) {
		return revisionResidueData{rows: []ResidueData{}}, nil
	}
	if err != nil {
		return revisionResidueData{}, fmt.Errorf("get the residue rows of the model file: %w", err)
	}
	deposited, err := s.database.ResidueValueSets.DepositedRowsOfEntry(ctx, revision.EntryID)
	if err != nil {
		return revisionResidueData{}, fmt.Errorf("get the residue data of the entry's Deposited model: %w", err)
	}
	rmsf, err := s.residueRMSFShown(ctx, revision)
	if err != nil {
		return revisionResidueData{}, fmt.Errorf("decide whether the revision shows rmsf: %w", err)
	}
	data, err := fileResidueData(*set, deposited, fileResidueFields{
		ensemble: isEnsembleModel(revision.Metadata),
		rmsf:     rmsf,
	})
	if err != nil {
		return revisionResidueData{}, fmt.Errorf("build the residue data read from the model file: %w", err)
	}
	return s.fileRowsWithShownConformerCounts(ctx, data, *set, revision)
}

// fileResidueFields says which of the rows and values a model file's read carries a revision
// returns.
type fileResidueFields struct {
	// ensemble is true for an Ensemble (isEnsembleModel): its whole-residue rows only, without
	// occupancy or conformer_count, as the schema says.
	ensemble bool
	// rmsf is true only where residueRMSFShown says so.
	rmsf bool
}

// residueRMSFShown says whether a revision returns the rmsf its file's rows carry: only an Ensemble
// (isEnsembleModel: by model_type or member_count), of an entry whose method is X-ray
// crystallography. The schema defines rmsf as the
// positional spread of an ensemble's members, so a Multiconformer model's conformers never give one,
// even when every residue carries the same letters. The rule superposes nothing, which holds for
// ensemble refinement against crystal data (every member in the crystal's frame) and not for bundles
// of other methods.
func (s *Server) residueRMSFShown(ctx context.Context, revision domainmodels.ModelRevision) (bool, error) {
	if !isEnsembleModel(revision.Metadata) {
		return false, nil
	}
	// The entry is what its active revision says; its edits pending, under review or rejected
	// never decide. An entry not published, or deleted, has no method to go by.
	entry, err := s.activeEntryRevision(ctx, revision.EntryID)
	if errors.Is(err, db.ErrEntryRevisionNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("get the entry's method: %w", err)
	}
	method := entry.Metadata.Method
	return method != nil && *method == domainmodels.StructureMethodXRayCrystallography, nil
}

// ownResidueData is the residue data a revision holds itself. Every field takes the source recorded
// for /metadata/residue_data; a revision without one was imported from the archive, so its rows are
// RCSB's. An rcsb source names the RCSB feature of each field, and for b_iso and occupancy the
// definition RCSB's feature follows (OWAB, AVERAGE_OCCUPANCY) on the row kinds that have values.
func ownResidueData(residues []domainmodels.ResidueData, fieldSources domainmodels.FieldSources) (revisionResidueData, error) {
	rows := residueDataFromModels(residues)
	base := ResidueValueSource{Source: ResidueValueSourceSourceRcsb}
	if recorded, ok := fieldSources[domainmodels.ModelFieldResidueData]; ok {
		source, err := residueValueSourceFromFieldSource(recorded)
		if err != nil {
			return revisionResidueData{}, fmt.Errorf("the revision's residue data source: %w", err)
		}
		base = source
	}
	present := residueFieldsPresent(rows)
	sourceOf := func(has bool, feature string, definition *ResidueValueDefinition, kinds residueRowKinds) *ResidueValueSource {
		if !has {
			return nil
		}
		source := base
		if source.Source == ResidueValueSourceSourceRcsb && feature != "" {
			source.Feature = ptr(feature)
		}
		if source.Source == ResidueValueSourceSourceRcsb && definition != nil {
			source.Definitions = definitionsOf(map[string]ResidueValueDefinition{
				cif.DefinitionsWholeResidue: *definition, cif.DefinitionsConformer: *definition,
			}, kinds)
		}
		return &source
	}
	sources := ResidueDataSources{
		Rscc: sourceOf(present.rscc, rcsbFeatureRSCC, nil, residueRowKinds{}),
		BIso: sourceOf(present.bIso, rcsbFeatureOWAB, ptr(ResidueValueDefinitionOwab),
			rowKindsWith(rows, func(row ResidueData) bool { return row.BIso != nil })),
		Occupancy: sourceOf(present.occupancy, rcsbFeatureAverageOccupancy, ptr(ResidueValueDefinitionAverageOccupancy),
			rowKindsWith(rows, func(row ResidueData) bool { return row.Occupancy != nil })),
		ConformerCount:  sourceOf(present.conformerCount, "", nil, residueRowKinds{}),
		Rmsf:            sourceOf(present.rmsf, "", nil, residueRowKinds{}),
		UniprotPosition: sourceOf(present.uniprotPosition, rcsbFeatureUniProtAlignment, nil, residueRowKinds{}),
	}
	return revisionResidueData{rows: rows, sources: sourcesOrNil(sources)}, nil
}

// fileResidueData is the residue data Dynamic PDB read from a revision's model file. An Ensemble
// (fields.ensemble) gets its whole-residue rows only, without occupancy or conformer_count, as the
// schema says: its letters, if any, are members, not conformers, and a file with one model frame
// still gives a residue without letters an occupancy. rmsf is returned where fields.rmsf says so.
// uniprot_position comes from the entry's Deposited model rows (see withUniProtPositions). Each
// computed field states its definition for the row kinds that have values, as the read's run
// recorded it.
func fileResidueData(
	set domainmodels.ResidueValueSet,
	deposited *domainmodels.DepositedResidueRows,
	fields fileResidueFields,
) (revisionResidueData, error) {
	rows := make([]ResidueData, 0, len(set.Rows))
	for _, row := range set.Rows {
		if fields.ensemble && row.AltID != "" {
			continue
		}
		key, err := residueKeyFromModel(row.Key)
		if err != nil {
			return revisionResidueData{}, fmt.Errorf("residue row %s %d %s: %w", row.LabelAsymID, row.LabelSeqID, row.LabelCompID, err)
		}
		item := ResidueData{
			LabelAsymId:    row.LabelAsymID,
			LabelSeqId:     row.LabelSeqID,
			LabelCompId:    nonEmptyStringPtr(row.LabelCompID),
			AuthAsymId:     nonEmptyStringPtr(row.AuthAsymID),
			AuthSeqId:      row.AuthSeqID,
			PdbxPdbInsCode: nonEmptyStringPtr(row.InsCode),
			LabelAltId:     nonEmptyStringPtr(row.AltID),
			ResidueKey:     &key,
			BIso:           row.BIso,
		}
		if !fields.ensemble {
			item.Occupancy = row.Occupancy
			item.ConformerCount = row.ConformerCount
		}
		if fields.rmsf && row.IsWholeResidue() {
			item.Rmsf = row.RMSF
		}
		rows = append(rows, item)
	}
	uniprotSource, err := withUniProtPositions(rows, deposited)
	if err != nil {
		return revisionResidueData{}, fmt.Errorf("join uniprot positions: %w", err)
	}
	present := residueFieldsPresent(rows)
	computed := func(has bool, field string, version *string, value func(ResidueData) bool) (*ResidueValueSource, error) {
		if !has {
			return nil, nil
		}
		return computedResidueValueSource(set, field, version, rows, value)
	}
	bIso, err := computed(present.bIso, "b_iso", set.SoftwareVersion, func(row ResidueData) bool { return row.BIso != nil })
	if err != nil {
		return revisionResidueData{}, err
	}
	occupancy, err := computed(present.occupancy, "occupancy", set.SoftwareVersion, func(row ResidueData) bool { return row.Occupancy != nil })
	if err != nil {
		return revisionResidueData{}, err
	}
	conformerCount, err := computed(present.conformerCount, "conformer_count", fieldRulesVersion(set, "conformer_count"),
		func(row ResidueData) bool { return row.ConformerCount != nil })
	if err != nil {
		return revisionResidueData{}, err
	}
	rmsf, err := computed(present.rmsf, "rmsf", fieldRulesVersion(set, "rmsf"), func(row ResidueData) bool { return row.Rmsf != nil })
	if err != nil {
		return revisionResidueData{}, err
	}
	sources := ResidueDataSources{
		BIso: bIso, Occupancy: occupancy, ConformerCount: conformerCount, Rmsf: rmsf, UniprotPosition: uniprotSource,
	}
	return revisionResidueData{rows: rows, sources: sourcesOrNil(sources)}, nil
}

// residueRowKinds says which row kinds have a field's values: whole-residue rows (no label_alt_id)
// and conformer rows.
type residueRowKinds struct {
	wholeResidue, conformer bool
}

func rowKindsWith(rows []ResidueData, hasValue func(ResidueData) bool) residueRowKinds {
	var kinds residueRowKinds
	for _, row := range rows {
		if !hasValue(row) {
			continue
		}
		if row.LabelAltId == nil {
			kinds.wholeResidue = true
		} else {
			kinds.conformer = true
		}
	}
	return kinds
}

// definitionsOf is a field's definitions for the row kinds that have its values; nil when none of
// them has a stated definition.
func definitionsOf(stated map[string]ResidueValueDefinition, kinds residueRowKinds) *ResidueValueDefinitions {
	var definitions ResidueValueDefinitions
	if definition, ok := stated[cif.DefinitionsWholeResidue]; ok && kinds.wholeResidue {
		definitions.WholeResidue = ptr(definition)
	}
	if definition, ok := stated[cif.DefinitionsConformer]; ok && kinds.conformer {
		definitions.Conformer = ptr(definition)
	}
	if definitions == (ResidueValueDefinitions{}) {
		return nil
	}
	return &definitions
}

// storedDefinitions reads a field's definitions from a coordinate read's run parameters
// (fields.<field>.definitions, cif.ResidueRowMethods): each row kind's definition; nil when the run
// states none. Only the reader writes them, so a row kind or definition it does not know is an error.
func storedDefinitions(parameters map[string]any, field string) (map[string]ResidueValueDefinition, error) {
	fields, _ := parameters["fields"].(map[string]any)
	rule, _ := fields[field].(map[string]any)
	raw, stated := rule["definitions"]
	if !stated {
		return nil, nil
	}
	byKind, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the definitions of %s are not an object", field)
	}
	definitions := make(map[string]ResidueValueDefinition, len(byKind))
	for kind, value := range byKind {
		name, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("the definitions of %s give %s a value that is not a name", field, kind)
		}
		definition, err := residueValueDefinition(name)
		if err != nil {
			return nil, fmt.Errorf("the definitions of %s: %w", field, err)
		}
		switch kind {
		case cif.DefinitionsWholeResidue, cif.DefinitionsConformer:
			definitions[kind] = definition
		default:
			return nil, fmt.Errorf("the definitions of %s name an unknown row kind %q", field, kind)
		}
	}
	return definitions, nil
}

// residueValueDefinition is the API's name for a definition the reader records.
func residueValueDefinition(name string) (ResidueValueDefinition, error) {
	switch name {
	case cif.DefinitionWeightedMean:
		return ResidueValueDefinitionWeightedMean, nil
	case cif.DefinitionOWAB:
		return ResidueValueDefinitionOwab, nil
	case cif.DefinitionAverageOccupancy:
		return ResidueValueDefinitionAverageOccupancy, nil
	default:
		return "", fmt.Errorf("unknown definition %q", name)
	}
}

// computedResidueValueSource is the source of one field's values read from a model file: the read's
// run, software and the field's rule version, the file, the part of the run's parameters that
// describes the field (residueFieldParameters), and the field's definitions for the row kinds of
// rows that have its values (hasValue), as the run states them.
func computedResidueValueSource(
	set domainmodels.ResidueValueSet,
	field string,
	version *string,
	rows []ResidueData,
	hasValue func(ResidueData) bool,
) (*ResidueValueSource, error) {
	stated, err := storedDefinitions(set.Parameters, field)
	if err != nil {
		return nil, fmt.Errorf("the %s source of the coordinate read: %w", field, err)
	}
	parameters := residueFieldParameters(set.Parameters, field)
	return &ResidueValueSource{
		Source:          ResidueValueSourceSourceComputed,
		SoftwareName:    set.SoftwareName,
		SoftwareVersion: version,
		RunId:           ptr(set.RunID),
		Parameters:      &parameters,
		ArtifactId:      ptr(set.ArtifactID),
		Sha256:          set.ArtifactSHA256,
		Definitions:     definitionsOf(stated, rowKindsWith(rows, hasValue)),
	}, nil
}

// residueFieldParameters is the part of a coordinate read's run parameters that describes one field:
// that field's rule (the run's fields.<field>, but its definitions, which the source returns as its
// own property), the rule for which rows a file gets (fields.rows), how the read numbered the file's
// residues (file_residue_key, residue_mapping and residue_mapping_file), and, for a file with several
// model frames, what its rows pool (members, pooling: b_iso's, cif.BIsoPooling). A field whose rule
// has an entry of its own keeps it, as the field's rule is the more specific: conformer_count's rows
// (whole-residue rows only, none for an ensemble), and rmsf's pooling (cif.MemberPooling, equal
// weights), which differs from what the rows' b_iso pools.
func residueFieldParameters(parameters map[string]any, field string) map[string]any {
	result := map[string]any{}
	if fields, ok := parameters["fields"].(map[string]any); ok {
		if rows, ok := fields["rows"]; ok {
			result["rows"] = rows
		}
		if rule, ok := fields[field].(map[string]any); ok {
			maps.Copy(result, rule)
			delete(result, "definitions")
		}
	}
	for _, key := range []string{"file_residue_key", "residue_mapping", "residue_mapping_file", "members", "pooling"} {
		if _, own := result[key]; own {
			continue
		}
		if value, ok := parameters[key]; ok {
			result[key] = value
		}
	}
	return result
}

// fieldRulesVersion is the version of the rule the read applied to one field, as the run's
// parameters record it (fields.<field>.rules_version: cif.ResidueCountVersion for conformer_count,
// cif.ResidueRMSFVersion for rmsf), or the run's software version when they record none.
func fieldRulesVersion(set domainmodels.ResidueValueSet, field string) *string {
	fields, _ := set.Parameters["fields"].(map[string]any)
	rule, _ := fields[field].(map[string]any)
	if version, ok := rule["rules_version"].(string); ok && version != "" {
		return &version
	}
	return set.SoftwareVersion
}

// authorResidue is the author numbering and residue type of a residue, the key on which rows read
// from a model file meet the entry's Deposited model rows: both files number residues alike in
// author numbering, which the deposited mmCIF maps (#218).
type authorResidue struct {
	chain   string
	number  int
	insCode string
	compID  string
}

func authorResidueOf(chain *string, number *int, insCode *string, compID *string) (authorResidue, bool) {
	if chain == nil || number == nil {
		return authorResidue{}, false
	}
	key := authorResidue{chain: *chain, number: *number}
	if insCode != nil {
		key.insCode = insertionCode(*insCode)
	}
	if compID != nil {
		key.compID = strings.TrimSpace(*compID)
	}
	return key, true
}

// insertionCode reads mmCIF's "no value" marks (? and .) as no insertion code.
func insertionCode(value string) string {
	value = strings.TrimSpace(value)
	if value == "?" || value == "." {
		return ""
	}
	return value
}

// withUniProtPositions sets the uniprot_position of rows read from a model file from the entry's
// Deposited model rows with the same author residue (authorResidue), on every row of the residue.
// It reads the Deposited rows at request time, so a UniProt update reaches every model of the entry
// without reading files again. An author residue the Deposited rows give two positions is left
// without one. It returns the source of the positions, nil when no row got one.
func withUniProtPositions(rows []ResidueData, deposited *domainmodels.DepositedResidueRows) (*ResidueValueSource, error) {
	if deposited == nil {
		return nil, nil
	}
	positions := map[authorResidue]string{}
	conflicting := map[authorResidue]bool{}
	for _, row := range deposited.Rows {
		if row.UniProtPosition == nil {
			continue
		}
		compID := row.LabelCompID
		key, ok := authorResidueOf(row.AuthAsymID, row.AuthSeqID, row.PDBxPDBInsCode, &compID)
		if !ok {
			continue
		}
		if known, seen := positions[key]; seen && known != *row.UniProtPosition {
			conflicting[key] = true
		}
		positions[key] = *row.UniProtPosition
	}
	matched := false
	for index := range rows {
		row := &rows[index]
		key, ok := authorResidueOf(row.AuthAsymId, row.AuthSeqId, row.PdbxPdbInsCode, row.LabelCompId)
		if !ok || conflicting[key] {
			continue
		}
		if position, found := positions[key]; found {
			row.UniprotPosition = ptr(position)
			matched = true
		}
	}
	if !matched {
		return nil, nil
	}
	source := ResidueValueSource{Source: ResidueValueSourceSourceRcsb}
	if deposited.Source != nil {
		recorded, err := residueValueSourceFromFieldSource(*deposited.Source)
		if err != nil {
			return nil, fmt.Errorf("the Deposited model's residue data: %w", err)
		}
		source = recorded
	}
	if source.Source == ResidueValueSourceSourceRcsb {
		source.Feature = ptr(rcsbFeatureUniProtAlignment)
	}
	return &source, nil
}

// residueValueSourceFromFieldSource is the residue value source of rows a revision holds, from the
// field source recorded for /metadata/residue_data.
func residueValueSourceFromFieldSource(recorded domainmodels.FieldSource) (ResidueValueSource, error) {
	var kind ResidueValueSourceSource
	switch recorded.Source {
	case domainmodels.FieldSourceRCSB:
		kind = ResidueValueSourceSourceRcsb
	case domainmodels.FieldSourceDepositor:
		kind = ResidueValueSourceSourceDepositor
	case domainmodels.FieldSourceFile:
		kind = ResidueValueSourceSourceFile
	default:
		return ResidueValueSource{}, fmt.Errorf("unknown residue data source %q", recorded.Source)
	}
	return ResidueValueSource{
		Source:      kind,
		Accession:   recorded.Accession,
		Release:     recorded.Release,
		RetrievedAt: recorded.RetrievedAt,
		ArtifactId:  recorded.ArtifactID,
		Sha256:      recorded.SHA256,
	}, nil
}

func residueKeyFromModel(key residuevalues.Key) (ResidueDataResidueKey, error) {
	switch key {
	case residuevalues.KeyLabel:
		return ResidueDataResidueKeyLabel, nil
	case residuevalues.KeyMapped:
		return ResidueDataResidueKeyMapped, nil
	case residuevalues.KeyAuthor:
		return ResidueDataResidueKeyAuthor, nil
	default:
		return "", fmt.Errorf("unknown residue key %q", key)
	}
}

// isEnsembleModel reports whether a revision is an Ensemble, by its model_type or its member_count:
// the schema leaves conformer_count out for those.
func isEnsembleModel(metadata domainmodels.ModelMetadata) bool {
	return metadata.MemberCount != nil ||
		(metadata.ModelType != nil && *metadata.ModelType == domainmodels.StructureModelTypeEnsemble)
}

// residueFields says which residue_data fields have a value on at least one row.
type residueFields struct {
	rscc, bIso, occupancy, conformerCount, rmsf, uniprotPosition bool
}

func residueFieldsPresent(rows []ResidueData) residueFields {
	var present residueFields
	for _, row := range rows {
		present.rscc = present.rscc || row.Rscc != nil
		present.bIso = present.bIso || row.BIso != nil
		present.occupancy = present.occupancy || row.Occupancy != nil
		present.conformerCount = present.conformerCount || row.ConformerCount != nil
		present.rmsf = present.rmsf || row.Rmsf != nil
		present.uniprotPosition = present.uniprotPosition || row.UniprotPosition != nil
	}
	return present
}

// sourcesOrNil leaves residue_data_sources out when no field has a source.
func sourcesOrNil(sources ResidueDataSources) *ResidueDataSources {
	if sources == (ResidueDataSources{}) {
		return nil
	}
	return &sources
}
