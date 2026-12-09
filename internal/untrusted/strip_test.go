package untrusted

import "testing"

func TestStripControl(t *testing.T) {
	cases := map[string]string{
		"plain ABAP\n\tWRITE 'ä'.\r\n":     "plain ABAP\n\tWRITE 'ä'.\r\n",
		"a\x1b[31mred\x1b[0m":              "ared",
		"a\x1b[2J\x1b[Hb":                  "ab",
		"t\x1b]0;window title\x07x":        "tx",
		"t\x1b]8;;http://h/\x1b\\link":     "tlink",
		"d\x1bP1$r0m\x1b\\e":               "de",
		"8bit\u009b2Jcsi":                  "8bitcsi",
		"8bit\u009d0;t\u009cosc":           "8bitosc",
		"nul\x00bel\x07bs\x08del\x7f":      "nulbelbsdel",
		"c1\u0085\u0090x\u009c":            "c1",
		"esc at end\x1b":                   "esc at end",
		"\x1b(Bcharset":                    "charset",
		"unterminated \x1b]0;never closed": "unterminated ",
	}
	for in, want := range cases {
		if got := StripControl(in); got != want {
			t.Errorf("StripControl(%q) = %q, want %q", in, got, want)
		}
	}
}
