package db_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"dynamic-pdb/backend/internal/db"
	"dynamic-pdb/backend/internal/models"
)

// crystal is one crystal of an entry's crystallography, as entry metadata holds it.
func crystal(id string, growth map[string]any, diffractionTemperatures ...any) map[string]any {
	diffractions := make([]map[string]any, 0, len(diffractionTemperatures))
	for index, temperature := range diffractionTemperatures {
		diffraction := map[string]any{"id": string(rune('1' + index))}
		if temperature != nil {
			diffraction["temperature_kelvin"] = temperature
		}
		diffractions = append(diffractions, diffraction)
	}
	value := map[string]any{"id": id, "diffractions": diffractions}
	if growth != nil {
		value["growth"] = growth
	}
	return value
}

func crystallography(crystals ...map[string]any) map[string]any {
	return map[string]any{"crystals": crystals}
}

// softwareMetric gives model a metric value that names its software; an empty name leaves it out.
func (f *modelSearchTestDB) softwareMetric(t *testing.T, model searchModel, key models.MetricKey, softwareName string) {
	t.Helper()
	metricID := uuid.New()
	var software *string
	if softwareName != "" {
		software = &softwareName
	}
	f.exec(t, `insert into metrics (id, key, value, software_name) values ($1, $2, 0.2, $3)`, metricID, string(key), software)
	f.exec(t, `insert into model_revision_metrics (model_revision_id, metric_id) values ($1, $2)`,
		model.revisionID, metricID)
}

func Test_should_match_the_space_group_of_the_active_entry_revision_when_models_are_searched(t *testing.T) {
	// given
	fixture := newModelSearchTestDB(t)
	orthorhombic := fixture.entry(t, map[string]any{"space_group": "P 21 21 21"})
	monoclinic := fixture.entry(t, map[string]any{"space_group": "P 1 21 1"})
	unknown := fixture.entry(t, map[string]any{})
	fixture.archivedRevision(t, unknown, map[string]any{"space_group": "C 1 2 1"})
	orthorhombicModel := fixture.model(t, orthorhombic, map[string]any{})
	monoclinicModel := fixture.model(t, monoclinic, map[string]any{})
	fixture.model(t, unknown, map[string]any{})

	runModelSearchCases(t, fixture, []modelSearchCase{
		{name: "as the entry states it", search: db.ModelSearch{SpaceGroups: []string{"P 21 21 21"}}, want: []string{orthorhombicModel.id}},
		{name: "ignoring case and spaces", search: db.ModelSearch{SpaceGroups: []string{" p212121 "}}, want: []string{orthorhombicModel.id}},
		{name: "settings are not folded", search: db.ModelSearch{SpaceGroups: []string{"P 21"}}, want: nil},
		{name: "several space groups mean any", search: db.ModelSearch{SpaceGroups: []string{"P212121", "P1211"}},
			want: []string{orthorhombicModel.id, monoclinicModel.id}},
		{name: "archived revision values do not match", search: db.ModelSearch{SpaceGroups: []string{"C 1 2 1"}}, want: nil},
	})
}

func Test_should_match_one_diffraction_or_one_crystal_within_both_bounds_when_models_are_searched_by_crystal_conditions(t *testing.T) {
	// given
	fixture := newModelSearchTestDB(t)
	cryo := fixture.entry(t, map[string]any{"crystallography": crystallography(
		crystal("1", map[string]any{"ph": 6.5, "temperature_kelvin": 293}, 100),
	)})
	roomTemperature := fixture.entry(t, map[string]any{"crystallography": crystallography(
		crystal("1", map[string]any{"ph": 8.0}, 293),
	)})
	twoCrystals := fixture.entry(t, map[string]any{"crystallography": crystallography(
		crystal("1", map[string]any{"ph": 4.0}, 90, 310),
		crystal("2", map[string]any{"ph": 9.0}),
	)})
	noConditions := fixture.entry(t, map[string]any{"crystallography": crystallography(
		crystal("1", map[string]any{"temperature_kelvin": 277}, nil),
	)})
	noCrystals := fixture.entry(t, map[string]any{})
	cryoModel := fixture.model(t, cryo, map[string]any{})
	roomTemperatureModel := fixture.model(t, roomTemperature, map[string]any{})
	twoCrystalsModel := fixture.model(t, twoCrystals, map[string]any{})
	fixture.model(t, noConditions, map[string]any{})
	fixture.model(t, noCrystals, map[string]any{})

	runModelSearchCases(t, fixture, []modelSearchCase{
		{name: "collection temperature bounds are inclusive",
			search: db.ModelSearch{CollectionTemperatureMin: ptr(100.0), CollectionTemperatureMax: ptr(293.0)},
			want:   []string{cryoModel.id, roomTemperatureModel.id}},
		{name: "any diffraction of any crystal counts", search: db.ModelSearch{CollectionTemperatureMin: ptr(300.0)},
			want: []string{twoCrystalsModel.id}},
		{name: "one diffraction must be within both bounds",
			search: db.ModelSearch{CollectionTemperatureMin: ptr(95.0), CollectionTemperatureMax: ptr(300.0)},
			want:   []string{cryoModel.id, roomTemperatureModel.id}},
		{name: "growth temperature is not collection temperature",
			search: db.ModelSearch{CollectionTemperatureMin: ptr(270.0), CollectionTemperatureMax: ptr(280.0)}, want: nil},
		{name: "missing collection temperature never matches", search: db.ModelSearch{CollectionTemperatureMax: ptr(10000.0)},
			want: []string{cryoModel.id, roomTemperatureModel.id, twoCrystalsModel.id}},
		{name: "growth pH bounds are inclusive", search: db.ModelSearch{GrowthPHMin: ptr(6.5), GrowthPHMax: ptr(8.0)},
			want: []string{cryoModel.id, roomTemperatureModel.id}},
		{name: "any crystal counts", search: db.ModelSearch{GrowthPHMin: ptr(8.5)}, want: []string{twoCrystalsModel.id}},
		{name: "one crystal must be within both bounds", search: db.ModelSearch{GrowthPHMin: ptr(5.0), GrowthPHMax: ptr(7.0)},
			want: []string{cryoModel.id}},
		{name: "missing growth pH never matches", search: db.ModelSearch{GrowthPHMax: ptr(14.0)},
			want: []string{cryoModel.id, roomTemperatureModel.id, twoCrystalsModel.id}},
		{name: "different filters must all match",
			search: db.ModelSearch{CollectionTemperatureMax: ptr(120.0), GrowthPHMax: ptr(5.0)},
			want:   []string{twoCrystalsModel.id}},
	})
}

func Test_should_match_the_models_own_altloc_fraction_and_authors_when_models_are_searched(t *testing.T) {
	// given
	fixture := newModelSearchTestDB(t)
	entry := fixture.entry(t, map[string]any{})
	deposited := fixture.model(t, entry, map[string]any{
		"altloc_fraction": 0.02, "authors": []string{"Fraser, J.S.", "van den Bedem, H."},
	})
	multiconformer := fixture.model(t, entry, map[string]any{"altloc_fraction": 0.35, "authors": nil})
	single := fixture.model(t, entry, map[string]any{"altloc_fraction": 0, "authors": []string{"Wankowicz, S.A."}})
	unread := fixture.model(t, entry, map[string]any{})
	fixture.inReviewRevision(t, unread)

	runModelSearchCases(t, fixture, []modelSearchCase{
		{name: "altloc fraction bounds are inclusive", search: db.ModelSearch{AltlocFractionMin: ptr(0.02), AltlocFractionMax: ptr(0.35)},
			want: []string{deposited.id, multiconformer.id}},
		{name: "a fraction of zero is a value", search: db.ModelSearch{AltlocFractionMax: ptr(0.0)}, want: []string{single.id}},
		{name: "missing altloc fraction never matches", search: db.ModelSearch{AltlocFractionMin: ptr(0.0)},
			want: []string{deposited.id, multiconformer.id, single.id}},
		{name: "author ignoring case", search: db.ModelSearch{Authors: []string{"fraser, j.s."}}, want: []string{deposited.id}},
		{name: "the whole name must match", search: db.ModelSearch{Authors: []string{"Fraser"}}, want: nil},
		{name: "several authors mean any", search: db.ModelSearch{Authors: []string{"Wankowicz, S.A.", "van den Bedem, H."}},
			want: []string{deposited.id, single.id}},
		{name: "different filters apply to the same model",
			search: db.ModelSearch{Authors: []string{"Fraser, J.S."}, AltlocFractionMin: ptr(0.1)}, want: nil},
	})
}

func Test_should_match_the_software_an_r_factor_names_when_models_are_searched_by_refinement_software(t *testing.T) {
	// given
	fixture := newModelSearchTestDB(t)
	entry := fixture.entry(t, map[string]any{})
	phenix := fixture.model(t, entry, map[string]any{})
	fixture.softwareMetric(t, phenix, models.MetricKeyRFree, "PHENIX")
	fixture.softwareMetric(t, phenix, models.MetricKeyClashscore, "MolProbity")
	shelx := fixture.model(t, entry, map[string]any{})
	fixture.softwareMetric(t, shelx, models.MetricKeyRWork, "SHELXL-97")
	unnamed := fixture.model(t, entry, map[string]any{})
	fixture.softwareMetric(t, unnamed, models.MetricKeyRFree, "")
	fixture.softwareMetric(t, unnamed, models.MetricKeyClashscore, "PHENIX")

	runModelSearchCases(t, fixture, []modelSearchCase{
		{name: "ignoring case", search: db.ModelSearch{RefinementSoftware: []string{"phenix"}}, want: []string{phenix.id}},
		{name: "r_work counts as r_free does", search: db.ModelSearch{RefinementSoftware: []string{"SHELXL-97"}}, want: []string{shelx.id}},
		{name: "the whole name must match", search: db.ModelSearch{RefinementSoftware: []string{"SHELXL"}}, want: nil},
		{name: "several programs mean any", search: db.ModelSearch{RefinementSoftware: []string{"PHENIX", "shelxl-97"}},
			want: []string{phenix.id, shelx.id}},
		{name: "software of other metrics does not count", search: db.ModelSearch{RefinementSoftware: []string{"MolProbity"}}, want: nil},
	})
}

func Test_should_refuse_a_metadata_bound_that_is_not_a_number_when_models_are_searched(t *testing.T) {
	// given
	fixture := newModelSearchTestDB(t)
	cases := map[string]db.ModelSearch{
		"collection temperature not a number": {CollectionTemperatureMin: ptr(nan())},
		"growth pH not a value":               {GrowthPHMax: ptr(inf())},
		"altloc fraction not a number":        {AltlocFractionMax: ptr(nan())},
	}
	for name, search := range cases {
		t.Run(name, func(t *testing.T) {
			// when
			_, err := fixture.database.Models.List(context.Background(), activeSearchFilters(search))

			// then
			require.ErrorIs(t, err, db.ErrInvalidModelSearch)
		})
	}
}
