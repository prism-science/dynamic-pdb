package models

import "github.com/google/uuid"

// ArchiveAnnotationCandidate is an active archive entry revision with no archive annotations yet.
type ArchiveAnnotationCandidate struct {
	EntryRevisionID uuid.UUID
	EntryID         string
	PDBID           string
}

// PolymerEntityArchiveAnnotations is what the archive annotates one polymer entity with.
type PolymerEntityArchiveAnnotations struct {
	ID                 uuid.UUID
	HostOrganisms      []PolymerEntityOrganism
	TaxonomyLineageIDs []int
	PfamDomains        []PolymerEntityPfamDomain
	EnzymeClasses      []string
}
