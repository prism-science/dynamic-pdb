package residuevalues

import (
	"encoding/binary"
	"fmt"
	"math"
	"slices"
)

// Layout of an encoded set (all integers varints, encoding/binary):
//
//	"DPRV" formatVersion
//	rows                          uvarint
//	strings                       uvarint count, then each: uvarint length, bytes
//	per row, in order:
//	  label asym                  uvarint string index
//	  label seq                   varint, the difference from the previous row's (0 before the first)
//	  label comp                  uvarint string index
//	  auth asym                   uvarint string index + 1, 0 for none
//	  flags                       byte: bit 0 author number present, bits 1-2 key (0 label, 1 mapped, 2 author)
//	  auth seq                    varint, the difference from the previous present one, only with bit 0
//	  insertion code              uvarint string index + 1, 0 for none
//	  alt                         uvarint string index + 1, 0 for the whole-residue row
//	columns                       uvarint count, then each:
//	  name                        uvarint length, bytes
//	  type                        byte (columnType)
//	  presence                    ceil(rows/8) bytes, bit i of byte i/8 for row i
//	  values                      one per present row, in row order
//
// Label and author numbers change by small steps along a chain, so the differences take one byte
// each; PostgreSQL compresses the stored value further (TOAST).

const (
	flagAuthSeq  = 1 << 0
	keyShift     = 1
	keyMask      = 0b11 << keyShift
	keyCodeLabel = 0
	keyCodeMap   = 1
	keyCodeAuth  = 2
)

// maxRows bounds the rows a set may hold: 16 rows for each of cif's 1,000,000 residues would be
// past it, but real files hold under 2 rows per residue.
const maxRows = 4_000_000

// Encode writes rows in the stored form. Rows keep their order. It fails for a row with an unknown
// key, a residue number outside int32, a value float32 cannot hold, a conformer count past 255, or
// more than maxRows rows.
func Encode(rows []Row) ([]byte, error) {
	if len(rows) > maxRows {
		return nil, fmt.Errorf("residue value set: %d rows, more than %d", len(rows), maxRows)
	}
	strings := newStringTable()
	for _, row := range rows {
		if err := row.Key.Validate(); err != nil {
			return nil, fmt.Errorf("residue value set: %w", err)
		}
		if !inInt32(row.LabelSeqID) || (row.AuthSeqID != nil && !inInt32(*row.AuthSeqID)) {
			return nil, fmt.Errorf("residue value set: residue number of %s %d out of range", row.LabelAsymID, row.LabelSeqID)
		}
		strings.add(row.LabelAsymID)
		strings.add(row.LabelCompID)
		for _, optional := range []string{row.AuthAsymID, row.InsCode, row.AltID} {
			if optional != "" {
				strings.add(optional)
			}
		}
	}
	out := append([]byte{}, magic...)
	out = append(out, formatVersion)
	out = binary.AppendUvarint(out, uint64(len(rows)))
	out = binary.AppendUvarint(out, uint64(len(strings.values)))
	for _, value := range strings.values {
		out = binary.AppendUvarint(out, uint64(len(value)))
		out = append(out, value...)
	}
	previousSeq, previousAuthSeq := 0, 0
	for _, row := range rows {
		out = binary.AppendUvarint(out, strings.index[row.LabelAsymID])
		out = binary.AppendVarint(out, int64(row.LabelSeqID-previousSeq))
		previousSeq = row.LabelSeqID
		out = binary.AppendUvarint(out, strings.index[row.LabelCompID])
		out = binary.AppendUvarint(out, strings.optionalIndex(row.AuthAsymID))
		flags := keyCode(row.Key) << keyShift
		if row.AuthSeqID != nil {
			flags |= flagAuthSeq
		}
		out = append(out, flags)
		if row.AuthSeqID != nil {
			out = binary.AppendVarint(out, int64(*row.AuthSeqID-previousAuthSeq))
			previousAuthSeq = *row.AuthSeqID
		}
		out = binary.AppendUvarint(out, strings.optionalIndex(row.InsCode))
		out = binary.AppendUvarint(out, strings.optionalIndex(row.AltID))
	}
	bIso, err := floatColumn(columnBIso, rows, func(row Row) *float64 { return row.BIso })
	if err != nil {
		return nil, fmt.Errorf("encode column %s: %w", columnBIso, err)
	}
	occupancy, err := floatColumn(columnOccupancy, rows, func(row Row) *float64 { return row.Occupancy })
	if err != nil {
		return nil, fmt.Errorf("encode column %s: %w", columnOccupancy, err)
	}
	counts, err := uint8Column(columnConformerCount, rows, func(row Row) *int { return row.ConformerCount })
	if err != nil {
		return nil, fmt.Errorf("encode column %s: %w", columnConformerCount, err)
	}
	rmsf, err := floatColumn(columnRMSF, rows, func(row Row) *float64 { return row.RMSF })
	if err != nil {
		return nil, fmt.Errorf("encode column %s: %w", columnRMSF, err)
	}
	columns := []encodedColumn{bIso, occupancy, counts, rmsf}
	// rscc, added after the first four, is written only on a set with its values, so a set without
	// them keeps the bytes it had before the column existed.
	if slices.ContainsFunc(rows, func(row Row) bool { return row.RSCC != nil }) {
		rscc, err := floatColumn(columnRSCC, rows, func(row Row) *float64 { return row.RSCC })
		if err != nil {
			return nil, fmt.Errorf("encode column %s: %w", columnRSCC, err)
		}
		columns = append(columns, rscc)
	}
	out = binary.AppendUvarint(out, uint64(len(columns)))
	for _, column := range columns {
		out = binary.AppendUvarint(out, uint64(len(column.name)))
		out = append(out, column.name...)
		out = append(out, byte(column.kind))
		out = append(out, column.presence...)
		out = append(out, column.values...)
	}
	return out, nil
}

func inInt32(value int) bool {
	return value >= math.MinInt32 && value <= math.MaxInt32
}

func keyCode(key Key) byte {
	switch key {
	case KeyLabel:
		return keyCodeLabel
	case KeyMapped:
		return keyCodeMap
	case KeyAuthor:
		return keyCodeAuth
	default:
		// Encode validates every key first.
		panic(fmt.Sprintf("residue value set: unknown key %q", key))
	}
}

func keyFromCode(code byte) (Key, error) {
	switch code {
	case keyCodeLabel:
		return KeyLabel, nil
	case keyCodeMap:
		return KeyMapped, nil
	case keyCodeAuth:
		return KeyAuthor, nil
	default:
		return "", fmt.Errorf("%w: unknown key code %d", ErrMalformed, code)
	}
}

// stringTable numbers the distinct strings of a set in the order they are first added; a row stores
// a string as its number.
type stringTable struct {
	values []string
	index  map[string]uint64
}

func newStringTable() *stringTable {
	return &stringTable{index: map[string]uint64{}}
}

func (t *stringTable) add(value string) {
	if _, seen := t.index[value]; seen {
		return
	}
	t.index[value] = uint64(len(t.values))
	t.values = append(t.values, value)
}

// optionalIndex stores an optional string: 0 for none, its number plus one otherwise.
func (t *stringTable) optionalIndex(value string) uint64 {
	if value == "" {
		return 0
	}
	return t.index[value] + 1
}

type encodedColumn struct {
	name     string
	kind     columnType
	presence []byte
	values   []byte
}

// floatColumn stores a column at float32 precision. It fails for a value float32 cannot hold (not a
// number, or infinite once converted), which Decode would refuse.
func floatColumn(name string, rows []Row, valueOf func(Row) *float64) (encodedColumn, error) {
	column := encodedColumn{name: name, kind: columnFloat32, presence: make([]byte, (len(rows)+7)/8)}
	for index, row := range rows {
		value := valueOf(row)
		if value == nil {
			continue
		}
		stored := float32(*value)
		if math.IsNaN(float64(stored)) || math.IsInf(float64(stored), 0) {
			return encodedColumn{}, fmt.Errorf("residue value set: %s %g of row %d does not fit a float32", name, *value, index)
		}
		column.presence[index/8] |= 1 << (index % 8)
		column.values = binary.LittleEndian.AppendUint32(column.values, math.Float32bits(stored))
	}
	return column, nil
}

func uint8Column(name string, rows []Row, valueOf func(Row) *int) (encodedColumn, error) {
	column := encodedColumn{name: name, kind: columnUint8, presence: make([]byte, (len(rows)+7)/8)}
	for index, row := range rows {
		value := valueOf(row)
		if value == nil {
			continue
		}
		if *value < 0 || *value > math.MaxUint8 {
			return encodedColumn{}, fmt.Errorf("residue value set: %s %d of row %d is outside 0..255", name, *value, index)
		}
		column.presence[index/8] |= 1 << (index % 8)
		column.values = append(column.values, byte(*value))
	}
	return column, nil
}

// Decode reads a stored set. It fails with ErrMalformed for bytes Encode did not write, never
// panics, and allocates no more than the input can describe.
func Decode(data []byte) ([]Row, error) {
	reader := &byteReader{data: data}
	if err := reader.readHeader(); err != nil {
		return nil, fmt.Errorf("decode header: %w", err)
	}
	rowCount, err := reader.count(maxRows)
	if err != nil {
		return nil, fmt.Errorf("decode row count: %w", err)
	}
	strings, err := reader.readStrings()
	if err != nil {
		return nil, fmt.Errorf("decode strings: %w", err)
	}
	// Each row takes at least 7 bytes.
	if rowCount > reader.remaining()/7 {
		return nil, fmt.Errorf("%w: %d rows in %d bytes", ErrMalformed, rowCount, reader.remaining())
	}
	rows := make([]Row, rowCount)
	var previous previousNumbers
	for index := range rows {
		if err := reader.readRow(&rows[index], strings, &previous); err != nil {
			return nil, fmt.Errorf("decode row %d: %w", index, err)
		}
	}
	if err := reader.readColumns(rows); err != nil {
		return nil, fmt.Errorf("decode columns: %w", err)
	}
	if reader.remaining() != 0 {
		return nil, fmt.Errorf("%w: %d bytes after the last column", ErrMalformed, reader.remaining())
	}
	return rows, nil
}

func (r *byteReader) readHeader() error {
	header, err := r.bytes(len(magic) + 1)
	if err != nil {
		return fmt.Errorf("read magic and version: %w", err)
	}
	if string(header[:len(magic)]) != string(magic) {
		return fmt.Errorf("%w: no magic", ErrMalformed)
	}
	if header[len(magic)] != formatVersion {
		return fmt.Errorf("%w: format version %d", ErrMalformed, header[len(magic)])
	}
	return nil
}

// readStrings reads the string table.
func (r *byteReader) readStrings() ([]string, error) {
	stringCount, err := r.count(r.remaining())
	if err != nil {
		return nil, fmt.Errorf("read string count: %w", err)
	}
	strings := make([]string, 0, stringCount)
	for index := range stringCount {
		length, err := r.count(r.remaining())
		if err != nil {
			return nil, fmt.Errorf("read length of string %d: %w", index, err)
		}
		value, err := r.bytes(length)
		if err != nil {
			return nil, fmt.Errorf("read string %d: %w", index, err)
		}
		strings = append(strings, string(value))
	}
	return strings, nil
}

// previousNumbers are the residue numbers of the rows read so far that the next row's are stored
// as differences from.
type previousNumbers struct {
	labelSeq, authSeq int64
}

// readRow reads one row's identity: everything but its column values.
func (r *byteReader) readRow(row *Row, strings []string, previous *previousNumbers) error {
	var err error
	if row.LabelAsymID, err = r.stringAt(strings, false); err != nil {
		return fmt.Errorf("read label_asym_id: %w", err)
	}
	if previous.labelSeq, err = r.delta(previous.labelSeq); err != nil {
		return fmt.Errorf("read label_seq_id: %w", err)
	}
	row.LabelSeqID = int(previous.labelSeq)
	if row.LabelCompID, err = r.stringAt(strings, false); err != nil {
		return fmt.Errorf("read label_comp_id: %w", err)
	}
	if row.AuthAsymID, err = r.stringAt(strings, true); err != nil {
		return fmt.Errorf("read auth_asym_id: %w", err)
	}
	flags, err := r.byte()
	if err != nil {
		return fmt.Errorf("read flags: %w", err)
	}
	if flags&^(flagAuthSeq|keyMask) != 0 {
		return fmt.Errorf("%w: unknown flags %08b", ErrMalformed, flags)
	}
	if row.Key, err = keyFromCode((flags & keyMask) >> keyShift); err != nil {
		return fmt.Errorf("read key: %w", err)
	}
	if flags&flagAuthSeq != 0 {
		if previous.authSeq, err = r.delta(previous.authSeq); err != nil {
			return fmt.Errorf("read auth_seq_id: %w", err)
		}
		authSeq := int(previous.authSeq)
		row.AuthSeqID = &authSeq
	}
	if row.InsCode, err = r.stringAt(strings, true); err != nil {
		return fmt.Errorf("read insertion code: %w", err)
	}
	if row.AltID, err = r.stringAt(strings, true); err != nil {
		return fmt.Errorf("read label_alt_id: %w", err)
	}
	return nil
}

func (r *byteReader) readColumns(rows []Row) error {
	columnCount, err := r.count(r.remaining())
	if err != nil {
		return fmt.Errorf("read column count: %w", err)
	}
	seen := map[string]bool{}
	for index := range columnCount {
		name, err := r.readColumn(rows)
		if err != nil {
			return fmt.Errorf("read column %d: %w", index, err)
		}
		if seen[name] {
			return fmt.Errorf("%w: column %q twice", ErrMalformed, name)
		}
		seen[name] = true
	}
	return nil
}

// readColumn reads one column and stores its values on the rows, or skips them for a column this
// package does not know (knownColumns). It returns the column's name.
func (r *byteReader) readColumn(rows []Row) (string, error) {
	nameLength, err := r.count(r.remaining())
	if err != nil {
		return "", fmt.Errorf("read column name length: %w", err)
	}
	nameBytes, err := r.bytes(nameLength)
	if err != nil {
		return "", fmt.Errorf("read column name: %w", err)
	}
	name := string(nameBytes)
	kindByte, err := r.byte()
	if err != nil {
		return "", fmt.Errorf("read type of column %q: %w", name, err)
	}
	kind := columnType(kindByte)
	width, err := kind.width()
	if err != nil {
		return "", fmt.Errorf("column %q: %w", name, err)
	}
	presence, err := r.bytes((len(rows) + 7) / 8)
	if err != nil {
		return "", fmt.Errorf("read presence of column %q: %w", name, err)
	}
	for index := range rows {
		if presence[index/8]&(1<<(index%8)) == 0 {
			continue
		}
		value, err := r.bytes(width)
		if err != nil {
			return "", fmt.Errorf("read column %q of row %d: %w", name, index, err)
		}
		if !knownColumns[name] {
			continue
		}
		if err := setColumnValue(&rows[index], name, kind, value); err != nil {
			return "", fmt.Errorf("row %d: %w", index, err)
		}
	}
	return name, nil
}

// knownColumns are the columns this package reads. Decode skips any other: a newer producer added
// it, and this reader does not return it.
var knownColumns = map[string]bool{
	columnBIso: true, columnOccupancy: true, columnConformerCount: true, columnRMSF: true, columnRSCC: true,
}

// setColumnValue stores one value of a known column (knownColumns) on its row.
func setColumnValue(row *Row, name string, kind columnType, value []byte) error {
	switch name {
	case columnBIso:
		decoded, err := float32Value(name, kind, value)
		if err != nil {
			return err
		}
		row.BIso = &decoded
	case columnOccupancy:
		decoded, err := float32Value(name, kind, value)
		if err != nil {
			return err
		}
		row.Occupancy = &decoded
	case columnRMSF:
		decoded, err := float32Value(name, kind, value)
		if err != nil {
			return err
		}
		row.RMSF = &decoded
	case columnConformerCount:
		if kind != columnUint8 {
			return fmt.Errorf("%w: column %s has type %d", ErrMalformed, name, kind)
		}
		count := int(value[0])
		row.ConformerCount = &count
	case columnRSCC:
		decoded, err := float32Value(name, kind, value)
		if err != nil {
			return err
		}
		row.RSCC = &decoded
	default:
		return fmt.Errorf("residue value set: unknown column %q", name)
	}
	return nil
}

// float32Value reads a value of a float32 column, refusing one that is not a finite number.
func float32Value(name string, kind columnType, value []byte) (float64, error) {
	if kind != columnFloat32 {
		return 0, fmt.Errorf("%w: column %s has type %d", ErrMalformed, name, kind)
	}
	decoded := roundedFloat32(math.Float32frombits(binary.LittleEndian.Uint32(value)))
	if math.IsNaN(decoded) || math.IsInf(decoded, 0) {
		return 0, fmt.Errorf("%w: column %s holds %v", ErrMalformed, name, decoded)
	}
	return decoded, nil
}

type byteReader struct {
	data   []byte
	offset int
}

func (r *byteReader) remaining() int {
	return len(r.data) - r.offset
}

func (r *byteReader) bytes(length int) ([]byte, error) {
	if length < 0 || length > r.remaining() {
		return nil, fmt.Errorf("%w: wants %d bytes at %d, has %d", ErrMalformed, length, r.offset, r.remaining())
	}
	value := r.data[r.offset : r.offset+length]
	r.offset += length
	return value, nil
}

func (r *byteReader) byte() (byte, error) {
	value, err := r.bytes(1)
	if err != nil {
		return 0, err
	}
	return value[0], nil
}

// count reads a uvarint that counts something, at most limit.
func (r *byteReader) count(limit int) (int, error) {
	value, read := binary.Uvarint(r.data[r.offset:])
	if read <= 0 {
		return 0, fmt.Errorf("%w: bad count at %d", ErrMalformed, r.offset)
	}
	// Every limit is an int32 or less (maxRows, a length of the stored bytes), so a larger value is
	// over it, and a value within int32 converts to int unchanged.
	if value > math.MaxInt32 || int(value) > limit {
		return 0, fmt.Errorf("%w: count %d at %d is over %d", ErrMalformed, value, r.offset, limit)
	}
	r.offset += read
	return int(value), nil
}

// maxDelta is the widest step between two int32 residue numbers, as Encode writes them.
const maxDelta = math.MaxInt32 - math.MinInt32

// delta reads a varint difference and adds it to previous. The difference may span the whole int32
// range; the number it gives must be an int32.
func (r *byteReader) delta(previous int64) (int64, error) {
	value, read := binary.Varint(r.data[r.offset:])
	if read <= 0 {
		return 0, fmt.Errorf("%w: bad number at %d", ErrMalformed, r.offset)
	}
	if value > maxDelta || value < -maxDelta {
		return 0, fmt.Errorf("%w: difference %d at %d out of range", ErrMalformed, value, r.offset)
	}
	r.offset += read
	next := previous + value
	if next > math.MaxInt32 || next < math.MinInt32 {
		return 0, fmt.Errorf("%w: number %d out of range", ErrMalformed, next)
	}
	return next, nil
}

// stringAt reads a string index; optional ones are stored +1, with 0 for none.
func (r *byteReader) stringAt(strings []string, optional bool) (string, error) {
	index, err := r.count(len(strings))
	if err != nil {
		return "", fmt.Errorf("read string index: %w", err)
	}
	if optional {
		if index == 0 {
			return "", nil
		}
		index--
	}
	if index >= len(strings) {
		return "", fmt.Errorf("%w: string %d of %d", ErrMalformed, index, len(strings))
	}
	return strings[index], nil
}
