package runner

import "testing"

func TestPyReprQuotingMatchesPython(t *testing.T) {
	cases := []struct{ in, want string }{
		{"plain", `'plain'`},
		{`say "hi"`, `'say "hi"'`},
		{"it's", `"it's"`},
		{`it's "quoted"`, `'it\'s "quoted"'`},
		{`back\slash`, `'back\\slash'`},
		{"tab\ttab", `'tab\ttab'`},
		{"line\nbreak", `'line\nbreak'`},
	}
	for _, tc := range cases {
		if got := pyRepr(tc.in); got != tc.want {
			t.Errorf("pyRepr(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
