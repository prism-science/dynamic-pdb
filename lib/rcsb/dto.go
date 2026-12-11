package rcsb

type Artifact struct {
	Filename string
	Format   string
	URI      string
	Contents []byte
}

type EntryDetails struct {
	Structure          EntryStructure            `json:"struct"`
	Keywords           EntryKeywords             `json:"struct_keywords"`
	Experiments        []EntryExperiment         `json:"exptl"`
	Crystals           []EntryCrystal            `json:"exptl_crystal"`
	CrystalGrowth      []EntryCrystalGrowth      `json:"exptl_crystal_grow"`
	Diffractions       []EntryDiffraction        `json:"diffrn"`
	Info               EntryInfo                 `json:"rcsb_entry_info"`
	Symmetry           EntrySymmetry             `json:"symmetry"`
	Identifiers        EntryContainerIdentifiers `json:"rcsb_entry_container_identifiers"`
	Authors            []EntryAuthor             `json:"audit_author"`
	Publication        EntryPublication          `json:"pubmed"`
	Refinements        []EntryRefinement         `json:"refine"`
	ValidationGeometry []EntryValidationGeometry `json:"pdbx_vrpt_summary_geometry"`
	Software           []EntrySoftware           `json:"software"`
	AccessionInfo      EntryAccessionInfo        `json:"rcsb_accession_info"`
	RevisionHistory    []EntryRevisionHistory    `json:"pdbx_audit_revision_history"`
	RevisionGroups     []EntryRevisionGroup      `json:"pdbx_audit_revision_group"`
	RevisionCategories []EntryRevisionCategory   `json:"pdbx_audit_revision_category"`
	ObsoleteRecords    []EntryObsoleteRecord     `json:"pdbx_database_PDB_obs_spr"`
	RelatedEntries     []EntryRelatedEntry       `json:"pdbx_database_related"`
}

// EntryRelatedEntry is one pdbx_database_related row: an entry related to this one, in the
// database DBName, with the content type the depositor gave the relationship.
type EntryRelatedEntry struct {
	DBName      string `json:"db_name"`
	DBID        string `json:"db_id"`
	ContentType string `json:"content_type"`
	Details     string `json:"details"`
}

// EntrySoftware is one software row of an entry: a program the depositors used, with
// its role (classification, for example "refinement") and, when given, its version.
type EntrySoftware struct {
	Classification string `json:"classification"`
	Name           string `json:"name"`
	Version        string `json:"version"`
	Ordinal        int    `json:"pdbx_ordinal"`
}

// EntryAccessionInfo is the release and version block of an RCSB entry. Dates
// are kept as the RFC 3339 strings RCSB returns.
type EntryAccessionInfo struct {
	StatusCode         string `json:"status_code"`
	InitialReleaseDate string `json:"initial_release_date"`
	RevisionDate       string `json:"revision_date"`
	MajorRevision      *int   `json:"major_revision"`
	MinorRevision      *int   `json:"minor_revision"`
}

// EntryRevisionHistory is one pdbx_audit_revision_history row: one released version of the
// entry. Ordinal numbers the versions in order; RevisionDate is the RFC 3339 string RCSB returns.
type EntryRevisionHistory struct {
	Ordinal         int    `json:"ordinal"`
	DataContentType string `json:"data_content_type"`
	MajorRevision   int    `json:"major_revision"`
	MinorRevision   int    `json:"minor_revision"`
	RevisionDate    string `json:"revision_date"`
}

type EntryRevisionGroup struct {
	Group           string `json:"group"`
	DataContentType string `json:"data_content_type"`
	RevisionOrdinal int    `json:"revision_ordinal"`
}

// EntryRevisionCategory is one pdbx_audit_revision_category row: an mmCIF category (atom_site,
// for example) that the version numbered RevisionOrdinal changed.
type EntryRevisionCategory struct {
	Category        string `json:"category"`
	DataContentType string `json:"data_content_type"`
	RevisionOrdinal int    `json:"revision_ordinal"`
}

// EntryObsoleteRecord is one pdbx_database_PDB_obs_spr row. PDBID holds the newer
// entries and ReplacePDBID the older ones, and either can list several
// space-separated PDB IDs. ID is OBSLTE in an obsoleted entry and SPRSDE in the
// entry that replaces it.
type EntryObsoleteRecord struct {
	ID           string `json:"id"`
	PDBID        string `json:"pdb_id"`
	ReplacePDBID string `json:"replace_pdb_id"`
	Date         string `json:"date"`
}

type EntryStructure struct {
	Title        string `json:"title"`
	Details      string `json:"pdbx_details"`
	ModelDetails string `json:"pdbx_model_details"`
}

// EntryKeywords is the struct_keywords block. Classification is the entry's one header
// classification, for example "LYASE".
type EntryKeywords struct {
	Classification string `json:"pdbx_keywords"`
}

type EntryExperiment struct {
	Method string `json:"method"`
}

type EntryCrystal struct {
	ID string `json:"id"`
}

type EntryCrystalGrowth struct {
	CrystalID         string   `json:"crystal_id"`
	PH                *float64 `json:"pH"`
	TemperatureKelvin *float64 `json:"temp"`
}

type EntryDiffraction struct {
	ID                string   `json:"id"`
	CrystalID         string   `json:"crystal_id"`
	TemperatureKelvin *float64 `json:"ambient_temp"`
}

type EntryInfo struct {
	CombinedResolution                    []float64 `json:"resolution_combined"`
	DepositedAtomCount                    *int      `json:"deposited_atom_count"`
	DepositedPolymerMonomerCount          *int      `json:"deposited_polymer_monomer_count"`
	DepositedModeledPolymerMonomerCount   *int      `json:"deposited_modeled_polymer_monomer_count"`
	DepositedUnmodeledPolymerMonomerCount *int      `json:"deposited_unmodeled_polymer_monomer_count"`
	DepositedPolymerEntityInstanceCount   *int      `json:"deposited_polymer_entity_instance_count"`
	NonpolymerBoundComponents             []string  `json:"nonpolymer_bound_components"`
	// MolecularWeight is the mass of the deposited polymer and non-polymer entities, without
	// solvent, in kilodaltons.
	MolecularWeight *float64 `json:"molecular_weight"`
	// SelectedPolymerEntityTypes is RCSB's summary of the polymer kinds in the entry, for example
	// "Protein (only)" or "Protein/NA".
	SelectedPolymerEntityTypes string `json:"selected_polymer_entity_types"`
}

type EntrySymmetry struct {
	SpaceGroup string `json:"space_group_name_H_M"`
}

type EntryContainerIdentifiers struct {
	PolymerEntityIDs []string `json:"polymer_entity_ids"`
	AssemblyIDs      []string `json:"assembly_ids"`
}

type EntryAuthor struct {
	Name string `json:"name"`
}

type EntryPublication struct {
	Affiliations []string `json:"rcsb_pubmed_affiliation_info"`
}

type EntryRefinement struct {
	RFree *float64 `json:"ls_R_factor_R_free"`
	RWork *float64 `json:"ls_R_factor_R_work"`
}

type EntryValidationGeometry struct {
	Clashscore                  *float64 `json:"clashscore"`
	RamachandranOutliersPercent *float64 `json:"percent_ramachandran_outliers"`
}

type PolymerEntityDetails struct {
	Entity          PolymerEntityData                 `json:"rcsb_polymer_entity"`
	Polymer         PolymerData                       `json:"entity_poly"`
	Identifiers     PolymerEntityContainerIdentifiers `json:"rcsb_polymer_entity_container_identifiers"`
	SourceOrganisms []SourceOrganism                  `json:"rcsb_entity_source_organism"`
	HostOrganisms   []SourceOrganism                  `json:"rcsb_entity_host_organism"`
	Annotations     []PolymerEntityAnnotation         `json:"rcsb_polymer_entity_annotation"`
	Alignments      []PolymerEntityAlignment          `json:"rcsb_polymer_entity_align"`
}

// PolymerEntityAnnotation is one rcsb_polymer_entity_annotation row. Type names the annotation's
// source vocabulary, for example "Pfam", "GO" or "InterPro".
type PolymerEntityAnnotation struct {
	Type         string `json:"type"`
	AnnotationID string `json:"annotation_id"`
	Name         string `json:"name"`
}

// LineageNode is one node of a lineage RCSB attaches to a value: a taxon above an organism, or
// an enzyme class above an EC number. RCSB repeats a node once per name it has.
type LineageNode struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Depth int    `json:"depth"`
}

type PolymerEntityData struct {
	Description string `json:"pdbx_description"`
	Fragment    string `json:"pdbx_fragment"`
	Mutation    string `json:"pdbx_mutation"`
	// ECLineage lists the entity's EC numbers with every enzyme class above them.
	ECLineage []LineageNode `json:"rcsb_ec_lineage"`
}

type PolymerData struct {
	Sequence          string `json:"pdbx_seq_one_letter_code"`
	CanonicalSequence string `json:"pdbx_seq_one_letter_code_can"`
	Type              string `json:"type"`
}

type PolymerEntityContainerIdentifiers struct {
	EntityID                     string                        `json:"entity_id"`
	AsymIDs                      []string                      `json:"asym_ids"`
	AuthAsymIDs                  []string                      `json:"auth_asym_ids"`
	ReferenceSequenceIdentifiers []ReferenceSequenceIdentifier `json:"reference_sequence_identifiers"`
}

type PolymerEntityAlignment struct {
	ProvenanceSource           string                         `json:"provenance_source"`
	ReferenceDatabaseName      string                         `json:"reference_database_name"`
	ReferenceDatabaseAccession string                         `json:"reference_database_accession"`
	AlignedRegions             []PolymerEntityAlignmentRegion `json:"aligned_regions"`
}

type PolymerEntityAlignmentRegion struct {
	EntityBeginSequenceID    int `json:"entity_beg_seq_id"`
	ReferenceBeginSequenceID int `json:"ref_beg_seq_id"`
	Length                   int `json:"length"`
}

type ReferenceSequenceIdentifier struct {
	DatabaseAccession string `json:"database_accession"`
	DatabaseName      string `json:"database_name"`
	ProvenanceSource  string `json:"provenance_source"`
}

// SourceOrganism is an organism of a polymer entity: one it comes from
// (rcsb_entity_source_organism) or one it was expressed in (rcsb_entity_host_organism).
// TaxonomyLineage lists the taxa above it and the organism itself.
type SourceOrganism struct {
	ScientificName  string        `json:"ncbi_scientific_name"`
	NCBITaxonomyID  *int          `json:"ncbi_taxonomy_id"`
	TaxonomyLineage []LineageNode `json:"taxonomy_lineage"`
}

// AssemblyDetails is one assembly of an entry.
type AssemblyDetails struct {
	Symmetries []AssemblySymmetry `json:"rcsb_struct_symmetry"`
}

// AssemblySymmetry is one rcsb_struct_symmetry row. Kind is "Global Symmetry", "Pseudo Symmetry"
// or "Local Symmetry"; OligomericState is, for example, "Monomer" or "Hetero 4-mer".
type AssemblySymmetry struct {
	Kind            string `json:"kind"`
	OligomericState string `json:"oligomeric_state"`
}

type PolymerEntityInstanceDetails struct {
	Identifiers    PolymerEntityInstanceContainerIdentifiers `json:"rcsb_polymer_entity_instance_container_identifiers"`
	SequenceScheme []PolymerSequenceScheme                   `json:"pdbx_poly_seq_scheme"`
	Features       []PolymerInstanceFeature                  `json:"rcsb_polymer_instance_feature"`
}

type PolymerEntityInstanceContainerIdentifiers struct {
	EntryID                    string   `json:"entry_id"`
	EntityID                   string   `json:"entity_id"`
	AsymID                     string   `json:"asym_id"`
	AuthAsymID                 string   `json:"auth_asym_id"`
	AuthToEntityPolySeqMapping []string `json:"auth_to_entity_poly_seq_mapping"`
}

type PolymerSequenceScheme struct {
	AsymID      string `json:"asym_id"`
	SequenceID  int    `json:"seq_id"`
	MonomerID   string `json:"mon_id"`
	AuthSeqNum  *int   `json:"auth_seq_num"`
	PDBStrandID string `json:"pdb_strand_id"`
	PDBInsCode  string `json:"pdb_ins_code"`
}

type PolymerInstanceFeature struct {
	Type      string                           `json:"type"`
	Positions []PolymerInstanceFeaturePosition `json:"feature_positions"`
}

type PolymerInstanceFeaturePosition struct {
	BeginSequenceID  int        `json:"beg_seq_id"`
	BeginComponentID string     `json:"beg_comp_id"`
	Values           []*float64 `json:"values"`
}
