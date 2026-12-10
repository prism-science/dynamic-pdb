package residuevalues

import (
	"encoding/binary"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func ptr[T any](value T) *T {
	return &value
}

func sampleRows() []Row {
	return []Row{
		{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "LYS", AuthAsymID: "A", AuthSeqID: ptr(51), Key: KeyMapped,
			BIso: ptr(18.123), Occupancy: ptr(0.75), ConformerCount: ptr(2), RMSF: ptr(0.4826)},
		{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "LYS", AuthAsymID: "A", AuthSeqID: ptr(51), AltID: "A", Key: KeyMapped,
			BIso: ptr(20.5), Occupancy: ptr(0.6)},
		{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "LYS", AuthAsymID: "A", AuthSeqID: ptr(51), AltID: "B", Key: KeyMapped,
			Occupancy: ptr(0.4)},
		{LabelAsymID: "A", LabelSeqID: 2, LabelCompID: "GLY", AuthAsymID: "A", AuthSeqID: ptr(52), InsCode: "A", Key: KeyMapped,
			BIso: ptr(9.0), Occupancy: ptr(1.0), ConformerCount: ptr(1)},
		{LabelAsymID: "B", LabelSeqID: -3, LabelCompID: "DA", Key: KeyLabel, ConformerCount: ptr(1)},
	}
}

func Test_should_read_back_the_rows_when_decoding_what_it_encoded(t *testing.T) {
	// given
	rows := sampleRows()

	// when
	encoded, err := Encode(rows)
	require.NoError(t, err)
	decoded, err := Decode(encoded)

	// then
	require.NoError(t, err)
	assert.Equal(t, rows, decoded)
}

func Test_should_read_back_rscc_values_when_a_set_has_them(t *testing.T) {
	// given: the per-residue RSCC set's rows, whole-residue rows with only an rscc each, one without.
	rows := []Row{
		{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "LYS", AuthAsymID: "A", AuthSeqID: ptr(51), Key: KeyMapped, RSCC: ptr(0.8123)},
		{LabelAsymID: "A", LabelSeqID: 2, LabelCompID: "GLY", AuthAsymID: "A", AuthSeqID: ptr(52), Key: KeyMapped, RSCC: ptr(-0.0456)},
		{LabelAsymID: "A", LabelSeqID: 3, LabelCompID: "SER", AuthAsymID: "A", AuthSeqID: ptr(53), Key: KeyMapped},
	}

	// when
	encoded, err := Encode(rows)
	require.NoError(t, err)
	decoded, err := Decode(encoded)

	// then
	require.NoError(t, err)
	assert.Equal(t, rows, decoded)
	assert.Equal(t, byte(5), encoded[columnCountOffset(t, encoded)])
}

func Test_should_write_no_rscc_column_when_no_row_has_an_rscc(t *testing.T) {
	// given: rows of a coordinate read, which has no rscc.
	rows := sampleRows()

	// when
	encoded, err := Encode(rows)
	require.NoError(t, err)

	// then: the four columns a coordinate read wrote before rscc existed, so its bytes do not change.
	assert.Equal(t, byte(4), encoded[columnCountOffset(t, encoded)])
}

func Test_should_read_back_residue_numbers_when_their_steps_span_the_whole_int32_range(t *testing.T) {
	// given: steps of 2^32-1 down and up, wider than an int32 themselves.
	rows := []Row{
		{LabelAsymID: "A", LabelSeqID: math.MaxInt32, LabelCompID: "ALA", Key: KeyLabel, AuthSeqID: ptr(-1)},
		{LabelAsymID: "A", LabelSeqID: math.MinInt32, LabelCompID: "ALA", Key: KeyLabel, AuthSeqID: ptr(math.MaxInt32)},
		{LabelAsymID: "A", LabelSeqID: math.MaxInt32, LabelCompID: "ALA", Key: KeyLabel, AuthSeqID: ptr(math.MinInt32)},
	}

	// when
	encoded, err := Encode(rows)
	require.NoError(t, err)
	decoded, err := Decode(encoded)

	// then
	require.NoError(t, err)
	assert.Equal(t, rows, decoded)
}

func Test_should_refuse_a_residue_number_step_when_it_is_past_int32_or_lands_outside_it(t *testing.T) {
	// given: steps a reader must refuse, each after a previous number.
	cases := map[string]struct {
		previous int64
		step     int64
	}{
		"step wider than any two int32s": {previous: math.MinInt32, step: maxDelta + 1},
		"step down past any two int32s":  {previous: math.MaxInt32, step: -maxDelta - 1},
		"number past int32":              {previous: 0, step: maxDelta},
	}

	// when
	errs := map[string]error{}
	for name, test := range cases {
		_, errs[name] = (&byteReader{data: binary.AppendVarint(nil, test.step)}).delta(test.previous)
	}

	// then
	for name := range cases {
		assert.ErrorIs(t, errs[name], ErrMalformed, name)
	}
}

func Test_should_read_back_no_rows_when_it_wrote_none(t *testing.T) {
	// given
	encoded, err := Encode(nil)
	require.NoError(t, err)

	// when
	decoded, err := Decode(encoded)

	// then
	require.NoError(t, err)
	assert.Empty(t, decoded)
}

func Test_should_give_back_the_shortest_decimal_when_reading_a_stored_value(t *testing.T) {
	// given: 18.123 is not a float32; stored, it reads back as written, not as 18.12299919128418.
	encoded, err := Encode([]Row{{LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "ALA", Key: KeyLabel, BIso: ptr(18.123456789)}})
	require.NoError(t, err)

	// when
	decoded, err := Decode(encoded)

	// then
	require.NoError(t, err)
	assert.Equal(t, 18.123457, *decoded[0].BIso)
}

func Test_should_skip_a_column_when_a_newer_producer_added_it(t *testing.T) {
	// given: a set with one more float column, "future_value", after the known ones.
	rows := sampleRows()[:1]
	encoded, err := Encode(rows)
	require.NoError(t, err)
	withNewColumn := appendColumn(t, encoded, "future_value", byte(columnFloat32), []byte{1}, []byte{0, 0, 128, 63})

	// when
	decoded, err := Decode(withNewColumn)

	// then
	require.NoError(t, err)
	assert.Equal(t, rows, decoded)
}

func Test_should_read_rows_without_rmsf_when_the_set_was_written_before_the_rmsf_column(t *testing.T) {
	// given: a set as the writer before rmsf stored it: the same rows and columns, without the last
	// column (rmsf, which no row has here: its name, type and presence bitmap).
	rows := sampleRows()[1:]
	encoded, err := Encode(rows)
	require.NoError(t, err)
	rmsfColumn := 1 + len(columnRMSF) + 1 + (len(rows)+7)/8
	older := append([]byte{}, encoded[:len(encoded)-rmsfColumn]...)
	older[columnCountOffset(t, encoded)]--

	// when
	decoded, err := Decode(older)

	// then
	require.NoError(t, err)
	assert.Equal(t, rows, decoded)
}

// appendColumn adds a column to an encoded set: it raises the column count (one byte in these
// tests) and appends the column.
func appendColumn(t *testing.T, encoded []byte, name string, kind byte, presence []byte, values []byte) []byte {
	t.Helper()
	columnsAt := columnCountOffset(t, encoded)
	require.Less(t, encoded[columnsAt], byte(127))
	out := append([]byte{}, encoded...)
	out[columnsAt]++
	out = binary.AppendUvarint(out, uint64(len(name)))
	out = append(out, name...)
	out = append(out, kind)
	out = append(out, presence...)
	return append(out, values...)
}

// columnCountOffset finds where the column count starts by decoding the identity part.
func columnCountOffset(t *testing.T, encoded []byte) int {
	t.Helper()
	reader := &byteReader{data: encoded, offset: len(magic) + 1}
	rowCount, err := reader.count(maxRows)
	require.NoError(t, err)
	stringCount, err := reader.count(reader.remaining())
	require.NoError(t, err)
	strings := make([]string, stringCount)
	for index := range strings {
		length, err := reader.count(reader.remaining())
		require.NoError(t, err)
		value, err := reader.bytes(length)
		require.NoError(t, err)
		strings[index] = string(value)
	}
	for range rowCount {
		_, err := reader.stringAt(strings, false)
		require.NoError(t, err)
		_, err = reader.delta(0)
		require.NoError(t, err)
		_, err = reader.stringAt(strings, false)
		require.NoError(t, err)
		_, err = reader.stringAt(strings, true)
		require.NoError(t, err)
		flags, err := reader.byte()
		require.NoError(t, err)
		if flags&flagAuthSeq != 0 {
			_, err = reader.delta(0)
			require.NoError(t, err)
		}
		_, err = reader.stringAt(strings, true)
		require.NoError(t, err)
		_, err = reader.stringAt(strings, true)
		require.NoError(t, err)
	}
	return reader.offset
}

func Test_should_refuse_to_write_a_row_when_it_could_not_be_read_back(t *testing.T) {
	// given
	cases := map[string]Row{
		"unknown key":          {LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "ALA", Key: "mixed"},
		"conformer count 256":  {LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "ALA", Key: KeyLabel, ConformerCount: ptr(256)},
		"negative count":       {LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "ALA", Key: KeyLabel, ConformerCount: ptr(-1)},
		"label number too big": {LabelAsymID: "A", LabelSeqID: 1 << 40, LabelCompID: "ALA", Key: KeyLabel},
		"B past float32":       {LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "ALA", Key: KeyLabel, BIso: ptr(1e40)},
		"occupancy past float32": {
			LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "ALA", Key: KeyLabel, Occupancy: ptr(-1e40),
		},
		"B not a number": {LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "ALA", Key: KeyLabel, BIso: ptr(math.NaN())},
		"RMSF infinite":  {LabelAsymID: "A", LabelSeqID: 1, LabelCompID: "ALA", Key: KeyLabel, RMSF: ptr(math.Inf(1))},
	}

	// when
	errs := map[string]error{}
	for name, row := range cases {
		_, errs[name] = Encode([]Row{row})
	}

	// then
	for name := range cases {
		assert.Error(t, errs[name], name)
	}
}

func Test_should_fail_as_malformed_when_the_bytes_are_not_a_set(t *testing.T) {
	// given
	encoded, err := Encode(sampleRows())
	require.NoError(t, err)
	cases := map[string][]byte{
		"empty":               {},
		"no magic":            []byte("XXXX\x01"),
		"other version":       append([]byte("DPRV"), 2),
		"cut off":             encoded[:len(encoded)-1],
		"trailing bytes":      append(append([]byte{}, encoded...), 0),
		"huge row count":      append([]byte("DPRV\x01"), binary.AppendUvarint(nil, 1<<40)...),
		"more rows than data": append([]byte("DPRV\x01"), binary.AppendUvarint(binary.AppendUvarint(nil, 1000), 0)...),
	}

	// when
	errs := map[string]error{}
	for name, data := range cases {
		_, errs[name] = Decode(data)
	}

	// then
	for name := range cases {
		assert.ErrorIs(t, errs[name], ErrMalformed, name)
	}
}

func Test_should_index_whole_residue_rows_by_author_numbering_and_leave_out_a_number_when_two_residues_share_it(t *testing.T) {
	// given: rows 0 and 3 are whole-residue rows with author numbers; a second residue numbered A 51
	// LYS would make the number ambiguous.
	rows := sampleRows()

	// when
	index := WholeResidueRowsByAuthor(rows)
	ambiguous := WholeResidueRowsByAuthor(append(rows, rows[0]))

	// then
	assert.Len(t, index, 2)
	assert.Equal(t, 1, index[AuthorResidue{AuthAsymID: "A", AuthSeqID: 51, LabelCompID: "LYS"}].LabelSeqID)
	assert.Equal(t, 2, index[AuthorResidue{AuthAsymID: "A", AuthSeqID: 52, InsCode: "A", LabelCompID: "GLY"}].LabelSeqID)
	assert.Len(t, ambiguous, 1)
}

func Test_should_refuse_a_producer_or_key_when_the_package_does_not_define_it(t *testing.T) {
	// given
	knownKeys := []Key{KeyLabel, KeyMapped, KeyAuthor}

	// when
	knownProducers := []error{ProducerCoordinateRead.Validate(), ProducerRSCC.Validate()}
	unknownProducer := Producer("rmsf").Validate()
	knownKeyErrs := make([]error, 0, len(knownKeys))
	for _, key := range knownKeys {
		knownKeyErrs = append(knownKeyErrs, key.Validate())
	}
	unknownKey := Key("mixed").Validate()

	// then
	for _, err := range knownProducers {
		assert.NoError(t, err)
	}
	assert.Error(t, unknownProducer)
	for index, err := range knownKeyErrs {
		assert.NoError(t, err, knownKeys[index])
	}
	assert.Error(t, unknownKey)
}

func FuzzDecode(f *testing.F) {
	// given: a set Encode wrote and an empty one, as seeds the fuzzer changes.
	encoded, err := Encode(sampleRows())
	require.NoError(f, err)
	f.Add(encoded)
	f.Add([]byte("DPRV\x01\x00\x00\x00"))
	f.Fuzz(func(t *testing.T, data []byte) {
		// when
		rows, err := Decode(data)

		// then: refused as malformed, or the rows write back to bytes that decode to the same rows.
		if err != nil {
			assert.ErrorIs(t, err, ErrMalformed)
			return
		}
		again, err := Encode(rows)
		if err != nil {
			return
		}
		decoded, err := Decode(again)
		require.NoError(t, err)
		assert.Equal(t, rows, decoded)
	})
}
