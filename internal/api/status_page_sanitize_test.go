package api

import (
	"strings"
	"testing"
)

func TestSanitizeCustomCSS(t *testing.T) {
	cases := []struct {
		name      string
		input     string
		forbidden []string
	}{
		{
			name:      "comment split import",
			input:     `@/**/import "https://evil.com/x.css"; body { color: red; }`,
			forbidden: []string{"@import"},
		},
		{
			name:      "comment split url",
			input:     `body { background: u/**/rl("https://evil.com/bg.png"); }`,
			forbidden: []string{"url("},
		},
		{
			name:      "image-set",
			input:     `body { background-image: image-set("https://evil.com/a.png" 1x); }`,
			forbidden: []string{"image-set", "evil.com"},
		},
		{
			name:      "webkit image-set",
			input:     `body { background-image: -webkit-image-set(url("https://evil.com/a.png") 1x); }`,
			forbidden: []string{"image-set", "evil.com"},
		},
		{
			name:      "backslash escape",
			input:     `body { background: \75 rl("https://evil.com/a.png"); }`,
			forbidden: []string{`\75`, "url("},
		},
		{
			name:      "style tag breakout",
			input:     `body { color: red; }</style><script>alert(1)</script>`,
			forbidden: []string{"<", ">"},
		},
		{
			name:      "expression and behavior",
			input:     `body { width: expression(alert(1)); behavior: url(x.htc); }`,
			forbidden: []string{"expression", "behavior"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := sanitizeCustomCSS(tc.input)
			lower := strings.ToLower(out)
			for _, bad := range tc.forbidden {
				if strings.Contains(lower, strings.ToLower(bad)) {
					t.Errorf("sanitized CSS %q still contains forbidden substring %q (input: %q)", out, bad, tc.input)
				}
			}
		})
	}

	valid := `body { color: #111; background-color: #fff; }`
	if got := sanitizeCustomCSS(valid); !strings.Contains(got, "color: #111") {
		t.Errorf("expected valid CSS to be preserved, got %q", got)
	}
}
