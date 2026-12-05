package importv1

import "testing"

// v1 wrote dates in several shapes; each becomes unix seconds, anything else "now".
func TestUnixParsesV1Dates(t *testing.T) {
	im := &importer{now: 42}
	for in, want := range map[string]int64{
		"2025-03-01T10:00:00Z":     1740823200,
		"2025-03-01T10:00:00.123Z": 1740823200,
		"2025-03-01 10:00:00":      1740823200, // SQLite datetime('now'), UTC
		"2025-03-01T10:00:00":      1740823200,
		"1740823200000":            1740823200, // epoch milliseconds
		"1740823200":               1740823200, // epoch seconds
		"":                         42,
		"yesterday":                42,
		"-5":                       42,
		"0":                        42,
	} {
		if got := im.unix(in); got != want {
			t.Errorf("unix(%q) = %d, want %d", in, got, want)
		}
	}
}
