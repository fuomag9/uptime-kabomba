package cssutil

import (
	"strings"

	cssscanner "github.com/gorilla/css/scanner"
)

// allowedAtRules are the only at-rules custom status-page CSS may use.
// Everything else - known-dangerous (@import, @namespace) or simply unknown
// - is stripped. Defaulting to deny (rather than blocking a rule blocklist)
// matters here: an at-keyword the scanner doesn't recognize as one of these
// is dropped rather than passed through, which is what closes comment-split
// obfuscation like "@im/**/port \"https://evil.example/x.css\";" - "@im" is
// not an allowed at-rule, so everything up to the next ";"/"{" (including
// the reassembled "port" and the string) is discarded with it, rather than
// individually surviving as "harmless" tokens that reassemble into a working
// @import once the comment between them is removed.
var allowedAtRules = map[string]bool{
	"@media":             true,
	"@supports":          true,
	"@font-face":         true,
	"@keyframes":         true,
	"@-webkit-keyframes": true,
	"@-moz-keyframes":    true,
	"@page":              true,
	"@container":         true,
	"@layer":             true,
	"@property":          true,
	"@scope":             true,
	"@starting-style":    true,
}

// SanitizeCustomCSS tokenizes the provided CSS (rather than pattern-matching
// on the raw string) and drops constructs that can turn a public status
// page's custom CSS into an exfiltration or tracking vector. Comments and
// backslash-containing tokens are replaced with a single space (never empty
// string) so adjacent tokens cannot glue back into "@import" or "url(".
// Passes repeat up to 3 times to reach a fixed point.
func SanitizeCustomCSS(css string) string {
	if css == "" {
		return ""
	}
	result := css
	for i := 0; i < 3; i++ {
		next := sanitizeCustomCSSPass(result)
		if next == result {
			break
		}
		result = next
	}
	return result
}

func sanitizeCustomCSSPass(css string) string {
	s := cssscanner.New(css)
	var out strings.Builder
	skipStatement := false

	for {
		tok := s.Next()
		if tok.Type == cssscanner.TokenEOF || tok.Type == cssscanner.TokenError {
			break
		}

		if strings.Contains(tok.Value, `\`) {
			out.WriteByte(' ')
			continue
		}

		if skipStatement {
			if tok.Type == cssscanner.TokenChar && (tok.Value == ";" || tok.Value == "{") {
				skipStatement = false
			}
			continue
		}

		lower := strings.ToLower(tok.Value)

		switch tok.Type {
		case cssscanner.TokenComment, cssscanner.TokenCDO, cssscanner.TokenCDC:
			out.WriteByte(' ')
			continue
		case cssscanner.TokenAtKeyword:
			if !allowedAtRules[lower] {
				skipStatement = true
				out.WriteByte(' ')
				continue
			}
		case cssscanner.TokenURI:
			// The whole url(...) - including its contents - is a single
			// token here; drop it entirely.
			out.WriteByte(' ')
			continue
		case cssscanner.TokenFunction:
			name := strings.TrimSuffix(lower, "(")
			if name == "url" || name == "url-prefix" || name == "domain" || name == "expression" ||
				name == "image-set" || name == "-webkit-image-set" || name == "cross-fade" || name == "src" {
				depth := 1
				for depth > 0 {
					t := s.Next()
					if t.Type == cssscanner.TokenEOF || t.Type == cssscanner.TokenError {
						break
					}
					if t.Type == cssscanner.TokenFunction || (t.Type == cssscanner.TokenChar && t.Value == "(") {
						depth++
					} else if t.Type == cssscanner.TokenChar && t.Value == ")" {
						depth--
					}
				}
				out.WriteByte(' ')
				continue
			}
		case cssscanner.TokenIdent, cssscanner.TokenString:
			if strings.Contains(lower, "javascript:") || strings.Contains(lower, "expression") ||
				strings.Contains(lower, "-moz-binding") || strings.Contains(lower, "behavior") {
				out.WriteByte(' ')
				continue
			}
		}

		out.WriteString(tok.Value)
	}

	result := out.String()
	// Defense in depth against anything the tokenizer pass above missed.
	result = strings.ReplaceAll(result, "<", "")
	result = strings.ReplaceAll(result, ">", "")
	return result
}
