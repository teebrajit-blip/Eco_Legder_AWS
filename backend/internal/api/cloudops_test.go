package api

import "testing"

func TestSanitizeFilename(t *testing.T) {
	cases := map[string]string{
		"batches.csv":               "batches.csv",
		"../dir/readings 2026.csv":  "readings_2026.csv",
		`C:\Users\me\data\B001.csv`: "B001.csv",
		"":                          "",
		"weird<>|name?.csv":         "weird___name_.csv",
	}
	for in, want := range cases {
		if got := sanitizeFilename(in); got != want {
			t.Errorf("sanitizeFilename(%q) = %q, want %q", in, got, want)
		}
	}
}
