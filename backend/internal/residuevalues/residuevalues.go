// Package residuevalues is the stored form of a model file's residue rows: one compact value per
// model file and producer in residue_value_sets.data (schema v0.4.0, "Residue rows").
//
// A set is columnar. The identity of every row (label chain, number, residue type, author numbering,
// alternate location letter, numbering key) comes first, then one column per value with a presence
// bitmap. A producer adds a value by adding a named column, without a format change. A reader skips
// columns it does not know, so a newer writer never breaks an older reader during a rollout.
package residuevalues

import (
	"errors"
	"fmt"
	"strconv"
)

// Producer names what wrote a set. One set per model file and producer.
type Producer string

const (
	// ProducerCoordinateRead: the coordinate-index job's read of the model file
	// (cif.ReadCoordinateIndex), with b_iso, occupancy, conformer_count and rmsf.
	ProducerCoordinateRead Producer = "coordinate_read"
	// ProducerRSCC: the model RSCC job's per-residue RSCC (backend/mmtbx/scripts/model_rscc.py), on
	// the whole-residue rows of the file's coordinate read, with rscc.
	ProducerRSCC Producer = "rscc"
)

// Validate fails for a producer this package does not define.
func (producer Producer) Validate() error {
	switch producer {
	case ProducerCoordinateRead, ProducerRSCC:
		return nil
	default:
		return fmt.Errorf("unknown residue value producer %q", producer)
	}
}

// Key says where a row's label numbering came from.
type Key string

const (
	// KeyLabel: the file's own label numbering.
	KeyLabel Key = "label"
	// KeyMapped: the entry's deposited mmCIF (_pdbx_poly_seq_scheme) gave author numbering its
	// label numbering.
	KeyMapped Key = "mapped"
	// KeyAuthor: author numbering only. Rows need label numbering today, so no writer stores it; it
	// is reserved so the stored form need not change if that rule does.
	KeyAuthor Key = "author"
)

// Validate fails for a key this package does not define.
func (key Key) Validate() error {
	switch key {
	case KeyLabel, KeyMapped, KeyAuthor:
		return nil
	default:
		return fmt.Errorf("unknown residue row key %q", key)
	}
}

// Row is one residue row. AltID is empty on the whole-residue row and set on a conformer row.
type Row struct {
	LabelAsymID string
	LabelSeqID  int
	LabelCompID string
	// AuthAsymID and InsCode are empty, AuthSeqID nil, when the file gives no author numbering.
	AuthAsymID string
	AuthSeqID  *int
	InsCode    string
	AltID      string
	Key        Key
	// The value columns; nil when the row has no value. RMSF is the residue's RMSF in Å across the
	// file's ensemble members, on whole-residue rows only (cif.ResidueRow.RMSF).
	BIso           *float64
	Occupancy      *float64
	ConformerCount *int
	RMSF           *float64
	RSCC           *float64
}

// IsWholeResidue reports whether the row is a residue's whole-residue row.
func (row Row) IsWholeResidue() bool {
	return row.AltID == ""
}

// AuthorResidue is the author numbering and residue type of a residue: what a program that writes
// author numbering (mmtbx, qFit) names a residue by.
type AuthorResidue struct {
	AuthAsymID  string
	AuthSeqID   int
	InsCode     string
	LabelCompID string
}

// WholeResidueRowsByAuthor indexes the whole-residue rows by author numbering and residue type, so
// a producer that reads author numbering finds the label numbering of a residue without a second
// mapping. Rows without an author residue number are left out, and so is an author residue two
// rows share (a file that numbers two residues alike), so a lookup never picks one of two.
func WholeResidueRowsByAuthor(rows []Row) map[AuthorResidue]Row {
	index := make(map[AuthorResidue]Row, len(rows))
	shared := map[AuthorResidue]bool{}
	for _, row := range rows {
		if !row.IsWholeResidue() || row.AuthSeqID == nil {
			continue
		}
		key := AuthorResidue{AuthAsymID: row.AuthAsymID, AuthSeqID: *row.AuthSeqID, InsCode: row.InsCode, LabelCompID: row.LabelCompID}
		if _, seen := index[key]; seen {
			shared[key] = true
			continue
		}
		index[key] = row
	}
	for key := range shared {
		delete(index, key)
	}
	return index
}

// ErrMalformed marks stored bytes this package cannot decode.
var ErrMalformed = errors.New("malformed residue value set")

// formatVersion is the first byte after the magic. Bump it only for a change older readers cannot
// skip; a new value column needs none.
const formatVersion = 1

var magic = []byte("DPRV")

// column names, as stored.
const (
	columnBIso           = "b_iso"
	columnOccupancy      = "occupancy"
	columnConformerCount = "conformer_count"
	columnRMSF           = "rmsf"
	columnRSCC           = "rscc"
)

// columnType is how a column's values are stored.
type columnType byte

const (
	// columnFloat32: 4 bytes, little endian, IEEE 754.
	columnFloat32 columnType = 1
	// columnUint8: 1 byte.
	columnUint8 columnType = 2
)

func (kind columnType) width() (int, error) {
	switch kind {
	case columnFloat32:
		return 4, nil
	case columnUint8:
		return 1, nil
	default:
		return 0, fmt.Errorf("%w: unknown column type %d", ErrMalformed, kind)
	}
}

// roundedFloat32 is the float64 a stored float32 stands for: the shortest decimal that reads back as
// the same float32, so 18.123 stored comes back as 18.123, not 18.12299919128418.
func roundedFloat32(value float32) float64 {
	parsed, err := strconv.ParseFloat(strconv.FormatFloat(float64(value), 'g', -1, 32), 64)
	if err != nil {
		// FormatFloat always writes a number ParseFloat reads.
		panic(fmt.Sprintf("re-read float32 %v: %v", value, err))
	}
	return parsed
}
