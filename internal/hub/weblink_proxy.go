package hub

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"

	"pierward/internal/protocol"
)

const (
	// maxProxyRewriteBodyBytes caps response buffering for HTML/CSS/JS rewriting so
	// unusually large assets degrade gracefully to pass-through streaming.
	maxProxyRewriteBodyBytes = 10 * 1024 * 1024
)

type proxyRewriteKind int

const (
	proxyRewriteNone proxyRewriteKind = iota
	proxyRewriteHTML
	proxyRewriteCSS
	proxyRewriteJS
)

func detectProxyRewriteKind(contentType string) proxyRewriteKind {
	ct := strings.TrimSpace(contentType)
	if ct == "" {
		return proxyRewriteNone
	}
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		mediaType = strings.ToLower(strings.TrimSpace(strings.Split(ct, ";")[0]))
	} else {
		mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	}
	switch mediaType {
	case "text/html", "application/xhtml+xml":
		return proxyRewriteHTML
	case "text/css":
		return proxyRewriteCSS
	case "application/javascript", "text/javascript", "application/x-javascript", "application/ecmascript", "text/ecmascript":
		return proxyRewriteJS
	default:
		return proxyRewriteNone
	}
}

func isRequestHTTPS(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

// rewriteProxyURL rewrites root-relative and upstream-origin URLs so they stay
// under proxyPrefix. Relative paths, external origins, non-HTTP schemes, and
// already-prefixed paths are returned unchanged.
func rewriteProxyURL(rawURL, proxyPrefix string, baseURL *url.URL) string {
	if rawURL == "" || proxyPrefix == "" || baseURL == nil {
		return rawURL
	}
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "?") {
		return rawURL
	}
	lower := strings.ToLower(trimmed)
	for _, skip := range []string{"data:", "javascript:", "mailto:", "tel:", "blob:", "about:", "ws:", "wss:", "file:", "ftp:"} {
		if strings.HasPrefix(lower, skip) {
			return rawURL
		}
	}
	if trimmed == proxyPrefix ||
		strings.HasPrefix(trimmed, proxyPrefix+"/") ||
		strings.HasPrefix(trimmed, proxyPrefix+"?") ||
		strings.HasPrefix(trimmed, proxyPrefix+"#") {
		return rawURL
	}

	basePath := strings.TrimRight(baseURL.Path, "/")
	rewritePath := func(pathAndSuffix string) string {
		// Split path from ?query and #fragment
		suffixIdx := strings.IndexAny(pathAndSuffix, "?#")
		pathPart := pathAndSuffix
		suffix := ""
		if suffixIdx >= 0 {
			pathPart = pathAndSuffix[:suffixIdx]
			suffix = pathAndSuffix[suffixIdx:]
		}
		if pathPart == "" {
			pathPart = "/"
		}
		if !strings.HasPrefix(pathPart, "/") {
			pathPart = "/" + pathPart
		}
		if basePath != "" {
			if pathPart == basePath {
				return proxyPrefix + "/" + suffix
			}
			if strings.HasPrefix(pathPart, basePath+"/") {
				return proxyPrefix + pathPart[len(basePath):] + suffix
			}
		}
		return proxyPrefix + pathPart + suffix
	}

	// Protocol-relative URL: //host/path
	if strings.HasPrefix(trimmed, "//") {
		lu, err := url.Parse(baseURL.Scheme + ":" + trimmed)
		if err != nil || !strings.EqualFold(lu.Host, baseURL.Host) {
			return rawURL
		}
		p := lu.EscapedPath()
		if p == "" {
			p = "/"
		}
		if lu.RawQuery != "" {
			p += "?" + lu.RawQuery
		}
		if lu.Fragment != "" {
			p += "#" + lu.Fragment
		}
		return rewritePath(p)
	}

	// Root-relative URL: /path...
	if strings.HasPrefix(trimmed, "/") {
		return rewritePath(trimmed)
	}

	// Absolute URL: http(s)://host/path
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		lu, err := url.Parse(trimmed)
		if err != nil || lu.Host == "" {
			return rawURL
		}
		if !strings.EqualFold(lu.Scheme, baseURL.Scheme) || !strings.EqualFold(lu.Host, baseURL.Host) {
			return rawURL
		}
		p := lu.EscapedPath()
		if p == "" {
			p = "/"
		}
		if lu.RawQuery != "" {
			p += "?" + lu.RawQuery
		}
		if lu.Fragment != "" {
			p += "#" + lu.Fragment
		}
		return rewritePath(p)
	}

	// Relative URL (e.g. "assets/app.css", "./main.js", "../img/logo.png"):
	// naturally resolves under proxyPrefix because the document lives under proxyPrefix/.
	return rawURL
}

func rewriteProxyRefresh(val, proxyPrefix string, baseURL *url.URL) string {
	// Format: "5; url=/login" or "0;URL='http://host/app'"
	lower := strings.ToLower(val)
	idx := strings.Index(lower, "url=")
	if idx < 0 {
		return val
	}
	prefix := val[:idx+4]
	rest := val[idx+4:]
	leadSpace := len(rest) - len(strings.TrimLeft(rest, " \t"))
	restTrim := rest[leadSpace:]
	if restTrim == "" {
		return val
	}
	var quote byte
	if restTrim[0] == '"' || restTrim[0] == '\'' {
		quote = restTrim[0]
		end := strings.IndexByte(restTrim[1:], quote)
		if end >= 0 {
			inner := restTrim[1 : 1+end]
			rewritten := rewriteProxyURL(inner, proxyPrefix, baseURL)
			return prefix + rest[:leadSpace] + string(quote) + rewritten + string(quote) + restTrim[2+end:]
		}
	}
	rewritten := rewriteProxyURL(restTrim, proxyPrefix, baseURL)
	return prefix + rest[:leadSpace] + rewritten
}

func rewriteProxySetCookie(rawCookie, proxyPrefix string, isHTTPS bool) (string, bool) {
	parts := strings.Split(rawCookie, ";")
	if len(parts) == 0 {
		return "", false
	}
	nameVal := strings.TrimSpace(parts[0])
	if nameVal == "" {
		return "", false
	}
	eq := strings.IndexByte(nameVal, '=')
	if eq > 0 && strings.EqualFold(strings.TrimSpace(nameVal[:eq]), sessionCookieName) {
		// Never allow a proxied container to overwrite PierWard's session cookie.
		return "", false
	}

	scopePath := proxyPrefix + "/"
	out := []string{nameVal}
	hasPath := false
	for _, rawAttr := range parts[1:] {
		attr := strings.TrimSpace(rawAttr)
		if attr == "" {
			continue
		}
		aKey := attr
		aVal := ""
		if idx := strings.IndexByte(attr, '='); idx >= 0 {
			aKey = strings.TrimSpace(attr[:idx])
			aVal = strings.TrimSpace(attr[idx+1:])
		}
		switch strings.ToLower(aKey) {
		case "domain":
			// Strip upstream Domain so browser binds the cookie to the Hub host.
			continue
		case "path":
			hasPath = true
			out = append(out, "Path="+scopePath)
		case "secure":
			if isHTTPS {
				out = append(out, "Secure")
			}
		case "samesite":
			if !isHTTPS && strings.EqualFold(aVal, "none") {
				out = append(out, "SameSite=Lax")
			} else {
				out = append(out, attr)
			}
		default:
			out = append(out, attr)
		}
	}
	if !hasPath {
		out = append(out, "Path="+scopePath)
	}
	return strings.Join(out, "; "), true
}

func rewriteProxyOriginHeader(origin, reqHost string, baseURL *url.URL) string {
	ou, err := url.Parse(strings.TrimSpace(origin))
	if err != nil || ou.Host == "" {
		return origin
	}
	if strings.EqualFold(ou.Host, reqHost) {
		return baseURL.Scheme + "://" + baseURL.Host
	}
	return origin
}

func rewriteProxyRefererHeader(referer, proxyPrefix string, baseURL *url.URL) string {
	ru, err := url.Parse(strings.TrimSpace(referer))
	if err != nil || ru.Path == "" {
		return referer
	}
	if !strings.HasPrefix(ru.Path, proxyPrefix) {
		return referer
	}
	rest := strings.TrimPrefix(ru.Path, proxyPrefix)
	target := *baseURL
	basePath := strings.TrimRight(baseURL.Path, "/")
	if rest == "" || rest == "/" {
		if baseURL.Path == "" {
			target.Path = "/"
		} else {
			target.Path = baseURL.Path
		}
	} else {
		target.Path = basePath + "/" + strings.TrimLeft(rest, "/")
	}
	target.RawQuery = ru.RawQuery
	target.Fragment = ru.Fragment
	return target.String()
}

// decompressProxyBody decodes gzip, deflate, or zstd response bodies up to
// maxProxyRewriteBodyBytes. Returns (decoded, true) if decoded (or uncompressed),
// or (nil, false) if the Content-Encoding is unsupported or exceeds the limit.
func decompressProxyBody(raw []byte, contentEncoding string) ([]byte, bool) {
	enc := strings.ToLower(strings.TrimSpace(contentEncoding))
	if enc == "" || enc == "identity" {
		return raw, true
	}
	readLimited := func(r io.Reader) ([]byte, bool) {
		data, err := io.ReadAll(io.LimitReader(r, maxProxyRewriteBodyBytes+1))
		if err != nil || len(data) > maxProxyRewriteBodyBytes {
			return nil, false
		}
		return data, true
	}
	switch enc {
	case "gzip", "x-gzip":
		gr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, false
		}
		defer gr.Close()
		return readLimited(gr)
	case "deflate":
		if zr, err := zlib.NewReader(bytes.NewReader(raw)); err == nil {
			defer zr.Close()
			if data, ok := readLimited(zr); ok {
				return data, true
			}
		}
		fr := flate.NewReader(bytes.NewReader(raw))
		defer fr.Close()
		return readLimited(fr)
	case "zstd":
		zr, err := zstd.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, false
		}
		defer zr.Close()
		return readLimited(zr)
	default:
		return nil, false
	}
}

func isCSSIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func readCSSQuotedString(s string, start int) (inner string, quote byte, end int, ok bool) {
	if start >= len(s) || (s[start] != '"' && s[start] != '\'') {
		return "", 0, start, false
	}
	quote = s[start]
	i := start + 1
	for i < len(s) {
		if s[i] == '\\' && i+1 < len(s) {
			i += 2
			continue
		}
		if s[i] == quote {
			return s[start+1 : i], quote, i + 1, true
		}
		i++
	}
	return "", 0, start, false
}

// rewriteProxyCSS rewrites url(...) and @import "..." statements in CSS while
// preserving comments and non-URL string literals.
func rewriteProxyCSS(css, proxyPrefix string, baseURL *url.URL) string {
	if css == "" || proxyPrefix == "" || baseURL == nil {
		return css
	}
	var out strings.Builder
	out.Grow(len(css) + 64)
	n := len(css)
	i := 0
	for i < n {
		// CSS block comment /* ... */
		if i+1 < n && css[i] == '/' && css[i+1] == '*' {
			end := strings.Index(css[i+2:], "*/")
			if end < 0 {
				out.WriteString(css[i:])
				return out.String()
			}
			out.WriteString(css[i : i+2+end+2])
			i += 2 + end + 2
			continue
		}

		// Non-URL quoted string literal (e.g. content: "url(/foo)")
		if css[i] == '"' || css[i] == '\'' {
			if _, _, end, ok := readCSSQuotedString(css, i); ok {
				out.WriteString(css[i:end])
				i = end
				continue
			}
		}

		// @import "..." or @import '...'
		if css[i] == '@' && i+7 <= n && strings.EqualFold(css[i:i+7], "@import") && (i+7 == n || !isCSSIdentChar(css[i+7])) {
			out.WriteString(css[i : i+7])
			i += 7
			wsStart := i
			for i < n && (css[i] == ' ' || css[i] == '\t' || css[i] == '\r' || css[i] == '\n') {
				i++
			}
			out.WriteString(css[wsStart:i])
			if i < n && (css[i] == '"' || css[i] == '\'') {
				if inner, q, end, ok := readCSSQuotedString(css, i); ok {
					rewritten := rewriteProxyURL(inner, proxyPrefix, baseURL)
					out.WriteByte(q)
					out.WriteString(rewritten)
					out.WriteByte(q)
					i = end
					continue
				}
			}
			continue
		}

		// url(...)
		if (css[i] == 'u' || css[i] == 'U') && i+4 <= n && strings.EqualFold(css[i:i+4], "url(") && (i == 0 || !isCSSIdentChar(css[i-1])) {
			out.WriteString(css[i : i+4])
			i += 4
			wsStart := i
			for i < n && (css[i] == ' ' || css[i] == '\t' || css[i] == '\r' || css[i] == '\n') {
				i++
			}
			out.WriteString(css[wsStart:i])
			if i < n && (css[i] == '"' || css[i] == '\'') {
				if inner, q, end, ok := readCSSQuotedString(css, i); ok {
					rewritten := rewriteProxyURL(inner, proxyPrefix, baseURL)
					out.WriteByte(q)
					out.WriteString(rewritten)
					out.WriteByte(q)
					i = end
					continue
				}
			} else {
				// Unquoted url(...)
				uStart := i
				for i < n && css[i] != ')' {
					if css[i] == '\\' && i+1 < n {
						i += 2
						continue
					}
					i++
				}
				rawToken := css[uStart:i]
				trimmed := strings.TrimRight(rawToken, " \t\r\n")
				trailing := rawToken[len(trimmed):]
				out.WriteString(rewriteProxyURL(trimmed, proxyPrefix, baseURL))
				out.WriteString(trailing)
				if i < n && css[i] == ')' {
					out.WriteByte(')')
					i++
				}
				continue
			}
		}

		out.WriteByte(css[i])
		i++
	}
	return out.String()
}

func isJSIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b == '$'
}

func isJSIdentPart(b byte) bool {
	return isJSIdentStart(b) || (b >= '0' && b <= '9')
}

func skipJSWhitespaceAndComments(s string, i int) int {
	n := len(s)
	for i < n {
		c := s[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			i++
			continue
		}
		if c == '/' && i+1 < n {
			if s[i+1] == '/' {
				i += 2
				for i < n && s[i] != '\n' {
					i++
				}
				continue
			}
			if s[i+1] == '*' {
				end := strings.Index(s[i+2:], "*/")
				if end < 0 {
					return n
				}
				i += 2 + end + 2
				continue
			}
		}
		break
	}
	return i
}

func readJSStringLiteral(s string, start int) (inner string, quote byte, end int, ok bool) {
	if start >= len(s) || (s[start] != '"' && s[start] != '\'') {
		return "", 0, start, false
	}
	quote = s[start]
	i := start + 1
	for i < len(s) {
		if s[i] == '\\' && i+1 < len(s) {
			i += 2
			continue
		}
		if s[i] == quote {
			return s[start+1 : i], quote, i + 1, true
		}
		if s[i] == '\n' || s[i] == '\r' {
			return "", 0, start, false
		}
		i++
	}
	return "", 0, start, false
}

// rewriteProxyJS rewrites static and dynamic ES module import specifiers
// (`from "/..."`, `import "/..."`, `import("/...")`) using a lexical scanner
// that skips comments, string literals, template literals, and regex literals.
func rewriteProxyJS(js, proxyPrefix string, baseURL *url.URL) string {
	if js == "" || proxyPrefix == "" || baseURL == nil {
		return js
	}
	// Fast path: if neither "import" nor "from" appears, skip scanning.
	if !strings.Contains(js, "import") && !strings.Contains(js, "from") {
		return js
	}

	var out strings.Builder
	out.Grow(len(js) + 64)
	n := len(js)
	i := 0
	canStartRegex := true
	prevSigChar := byte(0) // previous significant non-whitespace char or token class
	prevWasIdent := false

	for i < n {
		c := js[i]

		// Line comment
		if c == '/' && i+1 < n && js[i+1] == '/' {
			start := i
			i += 2
			for i < n && js[i] != '\n' {
				i++
			}
			out.WriteString(js[start:i])
			continue
		}

		// Block comment
		if c == '/' && i+1 < n && js[i+1] == '*' {
			end := strings.Index(js[i+2:], "*/")
			if end < 0 {
				out.WriteString(js[i:])
				return out.String()
			}
			out.WriteString(js[i : i+2+end+2])
			i += 2 + end + 2
			continue
		}

		// Regex literal
		if c == '/' && canStartRegex {
			start := i
			i++
			inClass := false
			closed := false
			for i < n {
				rc := js[i]
				if rc == '\\' && i+1 < n {
					i += 2
					continue
				}
				if rc == '[' {
					inClass = true
				} else if rc == ']' {
					inClass = false
				} else if rc == '/' && !inClass {
					i++
					for i < n && isJSIdentPart(js[i]) {
						i++
					}
					closed = true
					break
				} else if rc == '\n' || rc == '\r' {
					break
				}
				i++
			}
			if closed {
				out.WriteString(js[start:i])
				canStartRegex = false
				prevSigChar = '/'
				prevWasIdent = false
				continue
			}
			// Fallback if not a closed regex
			out.WriteByte('/')
			i = start + 1
			canStartRegex = true
			prevSigChar = '/'
			prevWasIdent = false
			continue
		}

		// Quoted string literal
		if c == '"' || c == '\'' {
			if _, _, end, ok := readJSStringLiteral(js, i); ok {
				out.WriteString(js[i:end])
				i = end
				canStartRegex = false
				prevSigChar = c
				prevWasIdent = false
				continue
			}
		}

		// Template literal `...` (with ${...} nesting)
		if c == '`' {
			start := i
			i++
			for i < n {
				if js[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if js[i] == '`' {
					i++
					break
				}
				if js[i] == '$' && i+1 < n && js[i+1] == '{' {
					i += 2
					depth := 1
					for i < n && depth > 0 {
						switch js[i] {
						case '\\':
							i += 2
							continue
						case '"', '\'':
							if _, _, end, ok := readJSStringLiteral(js, i); ok {
								i = end
								continue
							}
						case '{':
							depth++
						case '}':
							depth--
						}
						i++
					}
					continue
				}
				i++
			}
			out.WriteString(js[start:i])
			canStartRegex = false
			prevSigChar = '`'
			prevWasIdent = false
			continue
		}

		// Identifier / keyword
		if isJSIdentStart(c) {
			start := i
			i++
			for i < n && isJSIdentPart(js[i]) {
				i++
			}
			ident := js[start:i]
			out.WriteString(ident)

			isMemberProp := prevSigChar == '.'
			if !isMemberProp && ident == "import" {
				next := skipJSWhitespaceAndComments(js, i)
				if next < n && (js[next] == '"' || js[next] == '\'') {
					// Side-effect import: import "/assets/app.css"
					if inner, q, end, ok := readJSStringLiteral(js, next); ok {
						rewritten := rewriteProxyURL(inner, proxyPrefix, baseURL)
						out.WriteString(js[i:next])
						out.WriteByte(q)
						out.WriteString(rewritten)
						out.WriteByte(q)
						i = end
						canStartRegex = false
						prevSigChar = q
						prevWasIdent = false
						continue
					}
				} else if next < n && js[next] == '(' {
					// Dynamic import: import("/assets/chunk.js")
					argStart := skipJSWhitespaceAndComments(js, next+1)
					if argStart < n && (js[argStart] == '"' || js[argStart] == '\'') {
						if inner, q, strEnd, ok := readJSStringLiteral(js, argStart); ok {
							afterStr := skipJSWhitespaceAndComments(js, strEnd)
							if afterStr < n && (js[afterStr] == ')' || js[afterStr] == ',') {
								rewritten := rewriteProxyURL(inner, proxyPrefix, baseURL)
								out.WriteString(js[i:argStart])
								out.WriteByte(q)
								out.WriteString(rewritten)
								out.WriteByte(q)
								i = strEnd
								canStartRegex = false
								prevSigChar = q
								prevWasIdent = false
								continue
							}
						}
					}
				}
			} else if !isMemberProp && ident == "from" && (prevWasIdent || prevSigChar == '}' || prevSigChar == '*') {
				next := skipJSWhitespaceAndComments(js, i)
				if next < n && (js[next] == '"' || js[next] == '\'') {
					if inner, q, end, ok := readJSStringLiteral(js, next); ok {
						rewritten := rewriteProxyURL(inner, proxyPrefix, baseURL)
						out.WriteString(js[i:next])
						out.WriteByte(q)
						out.WriteString(rewritten)
						out.WriteByte(q)
						i = end
						canStartRegex = false
						prevSigChar = q
						prevWasIdent = false
						continue
					}
				}
			}

			switch ident {
			case "return", "throw", "case", "in", "of", "typeof", "void", "delete", "new", "yield", "await", "else", "do":
				canStartRegex = true
			default:
				canStartRegex = false
			}
			prevSigChar = 0
			prevWasIdent = true
			continue
		}

		// Whitespace
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			out.WriteByte(c)
			i++
			continue
		}

		// Numbers
		if c >= '0' && c <= '9' {
			out.WriteByte(c)
			i++
			canStartRegex = false
			prevSigChar = c
			prevWasIdent = false
			continue
		}

		// Punctuation / operators
		out.WriteByte(c)
		i++
		prevSigChar = c
		prevWasIdent = false
		switch c {
		case ')', ']', '}':
			canStartRegex = false
		default:
			canStartRegex = true
		}
	}
	return out.String()
}

func rewriteProxyImportMapJSON(rawJSON, proxyPrefix string, baseURL *url.URL) string {
	var parsed map[string]any
	if err := json.Unmarshal([]byte(rawJSON), &parsed); err != nil {
		return rawJSON
	}
	changed := false
	rewriteMap := func(m map[string]any) {
		for k, v := range m {
			if s, ok := v.(string); ok {
				rw := rewriteProxyURL(s, proxyPrefix, baseURL)
				if rw != s {
					m[k] = rw
					changed = true
				}
			}
		}
	}
	if imports, ok := parsed["imports"].(map[string]any); ok {
		rewriteMap(imports)
	}
	if scopes, ok := parsed["scopes"].(map[string]any); ok {
		newScopes := make(map[string]any, len(scopes))
		for sk, sv := range scopes {
			rwKey := rewriteProxyURL(sk, proxyPrefix, baseURL)
			if rwKey != sk {
				changed = true
			}
			if sm, ok := sv.(map[string]any); ok {
				rewriteMap(sm)
			}
			newScopes[rwKey] = sv
		}
		parsed["scopes"] = newScopes
	}
	if !changed {
		return rawJSON
	}
	b, err := json.Marshal(parsed)
	if err != nil {
		return rawJSON
	}
	return string(b)
}

func rewriteProxySrcset(val, proxyPrefix string, baseURL *url.URL) string {
	var out strings.Builder
	n := len(val)
	i := 0
	first := true
	for i < n {
		// Skip whitespace and stray commas
		for i < n && (val[i] == ' ' || val[i] == '\t' || val[i] == '\r' || val[i] == '\n' || val[i] == ',') {
			i++
		}
		if i >= n {
			break
		}
		if !first {
			out.WriteString(", ")
		}
		first = false

		uStart := i
		if strings.HasPrefix(strings.ToLower(val[i:]), "data:") {
			// data: URIs contain a comma before the base64 payload; read until whitespace.
			for i < n && val[i] != ' ' && val[i] != '\t' && val[i] != '\r' && val[i] != '\n' {
				i++
			}
		} else {
			for i < n && val[i] != ' ' && val[i] != '\t' && val[i] != '\r' && val[i] != '\n' && val[i] != ',' {
				i++
			}
		}
		rawU := val[uStart:i]
		out.WriteString(rewriteProxyURL(rawU, proxyPrefix, baseURL))

		// Copy optional width/density descriptor up to next comma
		dStart := i
		for i < n && val[i] != ',' {
			i++
		}
		desc := strings.TrimSpace(val[dStart:i])
		if desc != "" {
			out.WriteByte(' ')
			out.WriteString(desc)
		}
		if i < n && val[i] == ',' {
			i++
		}
	}
	return out.String()
}

func buildProxyShimScript(proxyPrefix string, baseURL *url.URL) string {
	basePath := strings.TrimRight(baseURL.Path, "/")
	origin := baseURL.Scheme + "://" + baseURL.Host
	pJSON, _ := json.Marshal(proxyPrefix)
	bJSON, _ := json.Marshal(basePath)
	oJSON, _ := json.Marshal(origin)

	// Compact, defensive client-side proxy shim that keeps dynamic SPA asset loads
	// (Next.js/Webpack/Vite CSS & JS chunks), fetch/XHR/EventSource API calls, and
	// History API navigations routed through the PierWard proxy prefix.
	return `<script data-pierward-proxy="1">(function(){` +
		`if(window.__pwProxyShim)return;window.__pwProxyShim=1;` +
		`var P=` + string(pJSON) + `,B=` + string(bJSON) + `,O=` + string(oJSON) + `,L=window.location.origin;` +
		`function rw(u){` +
		`if(typeof u!=="string"||!u)return u;` +
		`var t=u.trim();if(!t||t[0]==="#"||t[0]==="?")return u;` +
		`if(/^(data:|javascript:|mailto:|tel:|blob:|about:|ws:|wss:)/i.test(t))return u;` +
		`if(t===P||t.indexOf(P+"/")===0||t.indexOf(P+"?")===0||t.indexOf(P+"#")===0)return u;` +
		`if(t[0]==="/"&&t[1]!=="/"){` +
		`if(B&&(t===B||t.indexOf(B+"/")===0||t.indexOf(B+"?")===0||t.indexOf(B+"#")===0)){` +
		`var r=t.slice(B.length);return P+(r||"/");` +
		`}return P+t;` +
		`}` +
		`if(O&&t.indexOf(O)===0){` +
		`var ch=t[O.length];if(!ch||ch==="/"||ch==="?"||ch==="#")return rw(t.slice(O.length)||"/");` +
		`}` +
		`if(L&&t.indexOf(L+"/")===0){` +
		`var p=t.slice(L.length);` +
		`if(p!==P&&p.indexOf(P+"/")!==0&&p.indexOf("/api/v1/stacks/")!==0)return L+rw(p);` +
		`}` +
		`return u;` +
		`}` +
		`function rwSrcset(s){` +
		`if(typeof s!=="string"||!s)return s;` +
		`return s.split(",").map(function(part){` +
		`var m=part.match(/^(\s*)(\S+)([\s\S]*)$/);` +
		`if(!m||/^data:/i.test(m[2]))return part;` +
		`return m[1]+rw(m[2])+m[3];` +
		`}).join(",");` +
		`}` +
		`try{` +
		`if(typeof window.fetch==="function"){` +
		`var oFetch=window.fetch;` +
		`window.fetch=function(input,init){` +
		`try{` +
		`if(typeof input==="string"){input=rw(input);}` +
		`else if(typeof URL!=="undefined"&&input instanceof URL){var nu=rw(input.href);if(nu!==input.href)input=nu;}` +
		`else if(typeof Request!=="undefined"&&input instanceof Request){var ru=rw(input.url);if(ru!==input.url)input=new Request(ru,input);}` +
		`}catch(e){}` +
		`return oFetch.call(this,input,init);` +
		`};` +
		`}` +
		`}catch(e){}` +
		`try{` +
		`var oOpen=XMLHttpRequest.prototype.open;` +
		`XMLHttpRequest.prototype.open=function(m,u){` +
		`var args=Array.prototype.slice.call(arguments);` +
		`if(typeof u==="string")args[1]=rw(u);` +
		`else if(typeof URL!=="undefined"&&u instanceof URL)args[1]=rw(u.href);` +
		`return oOpen.apply(this,args);` +
		`};` +
		`}catch(e){}` +
		`try{` +
		`if(typeof window.EventSource==="function"){` +
		`var OES=window.EventSource;` +
		`window.EventSource=function(u,cfg){return cfg!==undefined?new OES(rw(String(u)),cfg):new OES(rw(String(u)));};` +
		`window.EventSource.prototype=OES.prototype;` +
		`}` +
		`}catch(e){}` +
		`try{` +
		`if(navigator&&typeof navigator.sendBeacon==="function"){` +
		`var oBeacon=navigator.sendBeacon.bind(navigator);` +
		`navigator.sendBeacon=function(u,d){return oBeacon(rw(String(u)),d);};` +
		`}` +
		`}catch(e){}` +
		`try{` +
		`["pushState","replaceState"].forEach(function(fn){` +
		`var orig=history[fn];if(typeof orig!=="function")return;` +
		`history[fn]=function(st,t,u){` +
		`if(arguments.length>=3&&u!=null&&u!==""){` +
		`var s=typeof u==="string"?u:(typeof URL!=="undefined"&&u instanceof URL?u.href:String(u));` +
		`return orig.call(this,st,t,rw(s));` +
		`}` +
		`return orig.apply(this,arguments);` +
		`};` +
		`});` +
		`}catch(e){}` +
		`try{` +
		`var oWinOpen=window.open;` +
		`if(typeof oWinOpen==="function"){` +
		`window.open=function(u){` +
		`var args=Array.prototype.slice.call(arguments);` +
		`if(typeof u==="string"&&u)args[0]=rw(u);` +
		`return oWinOpen.apply(this,args);` +
		`};` +
		`}` +
		`}catch(e){}` +
		`try{` +
		`var oSetAttr=Element.prototype.setAttribute;` +
		`Element.prototype.setAttribute=function(name,val){` +
		`if(typeof name==="string"&&val!=null){` +
		`var ln=name.toLowerCase();` +
		`if(ln==="integrity"&&(this.tagName==="LINK"||this.tagName==="SCRIPT"))return;` +
		`if(ln==="href"||ln==="src"||ln==="action"||ln==="formaction"||ln==="poster"||ln==="data"){val=rw(String(val));}` +
		`else if(ln==="srcset"||ln==="imagesrcset"){val=rwSrcset(String(val));}` +
		`}` +
		`return oSetAttr.call(this,name,val);` +
		`};` +
		`}catch(e){}` +
		`function patchProp(proto,prop,isIntegrity){` +
		`try{` +
		`if(!proto)return;` +
		`var d=Object.getOwnPropertyDescriptor(proto,prop);` +
		`if(!d||!d.set||!d.configurable)return;` +
		`Object.defineProperty(proto,prop,{` +
		`configurable:true,enumerable:d.enumerable,get:d.get,` +
		`set:isIntegrity?function(){}:function(v){return d.set.call(this,typeof v==="string"?rw(v):v);}` +
		`});` +
		`}catch(e){}` +
		`}` +
		`patchProp(typeof HTMLScriptElement!=="undefined"&&HTMLScriptElement.prototype,"src",false);` +
		`patchProp(typeof HTMLScriptElement!=="undefined"&&HTMLScriptElement.prototype,"integrity",true);` +
		`patchProp(typeof HTMLLinkElement!=="undefined"&&HTMLLinkElement.prototype,"href",false);` +
		`patchProp(typeof HTMLLinkElement!=="undefined"&&HTMLLinkElement.prototype,"integrity",true);` +
		`patchProp(typeof HTMLImageElement!=="undefined"&&HTMLImageElement.prototype,"src",false);` +
		`patchProp(typeof HTMLIFrameElement!=="undefined"&&HTMLIFrameElement.prototype,"src",false);` +
		`patchProp(typeof HTMLAnchorElement!=="undefined"&&HTMLAnchorElement.prototype,"href",false);` +
		`patchProp(typeof HTMLFormElement!=="undefined"&&HTMLFormElement.prototype,"action",false);` +
		`patchProp(typeof HTMLSourceElement!=="undefined"&&HTMLSourceElement.prototype,"src",false);` +
		`patchProp(typeof HTMLMediaElement!=="undefined"&&HTMLMediaElement.prototype,"src",false);` +
		`})();</script>`
}

type htmlAttr struct {
	prefix    string // leading whitespace before attr name
	rawName   string
	lowerName string
	hasEq     bool
	eqPart    string // "=" plus surrounding whitespace
	quote     byte   // '"', '\'', or 0 if unquoted
	rawVal    string // unquoted raw value (still HTML-escaped as in source)
}

func isHTMLFullDocument(s string) bool {
	// Inspect prefix (up to 4 KB) for <!doctype, <html, or <head
	sample := s
	if len(sample) > 4096 {
		sample = sample[:4096]
	}
	lower := strings.ToLower(sample)
	return strings.Contains(lower, "<!doctype") || strings.Contains(lower, "<html") || strings.Contains(lower, "<head")
}

func isHTMLSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n' || b == '\f'
}

func isHTMLTagNameChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_' || b == ':'
}

// findClosingRawTag locates `</tagName` (case-insensitive) followed by space, '>', or '/'.
func findClosingRawTag(s string, start int, lowerTag string) int {
	n := len(s)
	tLen := len(lowerTag)
	for i := start; i+2+tLen <= n; i++ {
		if s[i] == '<' && s[i+1] == '/' && strings.EqualFold(s[i+2:i+2+tLen], lowerTag) {
			after := i + 2 + tLen
			if after == n || isHTMLSpace(s[after]) || s[after] == '>' || s[after] == '/' {
				return i
			}
		}
	}
	return -1
}

// rewriteProxyHTML performs a byte-preserving single-pass rewrite of HTML so
// root-relative & upstream-origin assets, links, forms, styles, and inline
// ES-module scripts resolve through proxyPrefix without breaking SSR hydration.
func rewriteProxyHTML(htmlBytes []byte, proxyPrefix string, baseURL *url.URL) []byte {
	if len(htmlBytes) == 0 || proxyPrefix == "" || baseURL == nil {
		return htmlBytes
	}
	s := string(htmlBytes)
	fullDoc := isHTMLFullDocument(s)
	shimInjected := !fullDoc
	shimScript := ""
	if fullDoc {
		shimScript = buildProxyShimScript(proxyPrefix, baseURL)
	}

	var out strings.Builder
	out.Grow(len(s) + len(shimScript) + 256)

	n := len(s)
	i := 0
	for i < n {
		lt := strings.IndexByte(s[i:], '<')
		if lt < 0 {
			out.WriteString(s[i:])
			break
		}
		out.WriteString(s[i : i+lt])
		i += lt

		// HTML comment <!-- ... -->
		if strings.HasPrefix(s[i:], "<!--") {
			end := strings.Index(s[i+4:], "-->")
			if end < 0 {
				out.WriteString(s[i:])
				break
			}
			out.WriteString(s[i : i+4+end+3])
			i += 4 + end + 3
			continue
		}

		// CDATA <![CDATA[ ... ]]>
		if strings.HasPrefix(s[i:], "<![CDATA[") {
			end := strings.Index(s[i+9:], "]]>")
			if end < 0 {
				out.WriteString(s[i:])
				break
			}
			out.WriteString(s[i : i+9+end+3])
			i += 9 + end + 3
			continue
		}

		// DOCTYPE or other declaration <!...> or processing instruction <?...>
		if i+1 < n && (s[i+1] == '!' || s[i+1] == '?') {
			gt := strings.IndexByte(s[i+2:], '>')
			if gt < 0 {
				out.WriteString(s[i:])
				break
			}
			out.WriteString(s[i : i+2+gt+1])
			i += 2 + gt + 1
			continue
		}

		// Closing tag </...>
		if i+1 < n && s[i+1] == '/' {
			gt := strings.IndexByte(s[i+2:], '>')
			if gt < 0 {
				out.WriteString(s[i:])
				break
			}
			out.WriteString(s[i : i+2+gt+1])
			i += 2 + gt + 1
			continue
		}

		// Opening tag <tagName ...>
		if i+1 >= n || !((s[i+1] >= 'a' && s[i+1] <= 'z') || (s[i+1] >= 'A' && s[i+1] <= 'Z')) {
			out.WriteByte('<')
			i++
			continue
		}

		tagStart := i
		nameStart := i + 1
		pos := nameStart
		for pos < n && isHTMLTagNameChar(s[pos]) {
			pos++
		}
		rawTagName := s[nameStart:pos]
		lowerTag := strings.ToLower(rawTagName)

		// Parse attributes until '>'
		var attrs []htmlAttr
		selfClosing := false
		trailing := ""
		closedTag := false
		for pos < n {
			wsStart := pos
			for pos < n && isHTMLSpace(s[pos]) {
				pos++
			}
			if pos >= n {
				break
			}
			if s[pos] == '>' {
				trailing = s[wsStart:pos]
				pos++
				closedTag = true
				break
			}
			if s[pos] == '/' && pos+1 < n && s[pos+1] == '>' {
				trailing = s[wsStart : pos+1]
				selfClosing = true
				pos += 2
				closedTag = true
				break
			}
			if s[pos] == '/' {
				// Stray slash inside tag
				pos++
				continue
			}

			aNameStart := pos
			for pos < n && !isHTMLSpace(s[pos]) && s[pos] != '=' && s[pos] != '>' && !(s[pos] == '/' && pos+1 < n && s[pos+1] == '>') {
				pos++
			}
			rawAttrName := s[aNameStart:pos]
			attr := htmlAttr{
				prefix:    s[wsStart:aNameStart],
				rawName:   rawAttrName,
				lowerName: strings.ToLower(rawAttrName),
			}

			// Optional = value
			eqScan := pos
			for eqScan < n && isHTMLSpace(s[eqScan]) {
				eqScan++
			}
			if eqScan < n && s[eqScan] == '=' {
				eqScan++
				for eqScan < n && isHTMLSpace(s[eqScan]) {
					eqScan++
				}
				attr.hasEq = true
				attr.eqPart = s[pos:eqScan]
				pos = eqScan
				if pos < n && (s[pos] == '"' || s[pos] == '\'') {
					q := s[pos]
					attr.quote = q
					valStart := pos + 1
					endQ := strings.IndexByte(s[valStart:], q)
					if endQ < 0 {
						// Unterminated quote: bail out and emit verbatim.
						closedTag = false
						break
					}
					attr.rawVal = s[valStart : valStart+endQ]
					pos = valStart + endQ + 1
				} else {
					valStart := pos
					for pos < n && !isHTMLSpace(s[pos]) && s[pos] != '>' {
						pos++
					}
					attr.rawVal = s[valStart:pos]
				}
			}
			attrs = append(attrs, attr)
		}

		if !closedTag {
			out.WriteString(s[tagStart:])
			break
		}

		// Inspect tag-specific semantics
		isMetaRefresh := false
		isMetaCSP := false
		scriptType := ""
		if lowerTag == "meta" {
			for _, a := range attrs {
				if a.lowerName == "http-equiv" && a.hasEq {
					ev := strings.ToLower(strings.TrimSpace(html.UnescapeString(a.rawVal)))
					if ev == "refresh" {
						isMetaRefresh = true
					} else if ev == "content-security-policy" {
						isMetaCSP = true
					}
				}
			}
		} else if lowerTag == "script" {
			for _, a := range attrs {
				if a.lowerName == "type" && a.hasEq {
					scriptType = strings.ToLower(strings.TrimSpace(html.UnescapeString(a.rawVal)))
				}
			}
		}

		// Rewrite attributes
		urlRewrittenOnTag := false
		isProxyManagedURL := false
		for idx := range attrs {
			a := &attrs[idx]
			if isMetaCSP && a.lowerName == "http-equiv" {
				a.rawName = "data-pierward-stripped-csp"
				continue
			}
			if !a.hasEq {
				continue
			}
			switch a.lowerName {
			case "href", "src", "action", "formaction", "poster", "data", "xlink:href":
				decoded := html.UnescapeString(a.rawVal)
				rewritten := rewriteProxyURL(decoded, proxyPrefix, baseURL)
				if rewritten != decoded {
					a.rawVal = html.EscapeString(rewritten)
					if a.quote == 0 {
						a.quote = '"'
					}
					urlRewrittenOnTag = true
					isProxyManagedURL = true
				} else if strings.HasPrefix(strings.TrimSpace(decoded), proxyPrefix+"/") {
					isProxyManagedURL = true
				}
			case "srcset", "imagesrcset":
				decoded := html.UnescapeString(a.rawVal)
				rewritten := rewriteProxySrcset(decoded, proxyPrefix, baseURL)
				if rewritten != decoded {
					a.rawVal = html.EscapeString(rewritten)
					if a.quote == 0 {
						a.quote = '"'
					}
				}
			case "style":
				decoded := html.UnescapeString(a.rawVal)
				rewritten := rewriteProxyCSS(decoded, proxyPrefix, baseURL)
				if rewritten != decoded {
					a.rawVal = html.EscapeString(rewritten)
					if a.quote == 0 {
						a.quote = '"'
					}
				}
			case "content":
				if isMetaRefresh {
					decoded := html.UnescapeString(a.rawVal)
					rewritten := rewriteProxyRefresh(decoded, proxyPrefix, baseURL)
					if rewritten != decoded {
						a.rawVal = html.EscapeString(rewritten)
						if a.quote == 0 {
							a.quote = '"'
						}
					}
				}
			}
		}

		// Emit opening tag
		out.WriteByte('<')
		out.WriteString(rawTagName)
		for _, a := range attrs {
			// Drop SRI integrity attribute on rewritten <link>/<script> so rewritten CSS/JS loads cleanly.
			if a.lowerName == "integrity" && (lowerTag == "link" || lowerTag == "script") && (urlRewrittenOnTag || isProxyManagedURL) {
				continue
			}
			out.WriteString(a.prefix)
			out.WriteString(a.rawName)
			if a.hasEq {
				out.WriteString(a.eqPart)
				if a.quote != 0 {
					out.WriteByte(a.quote)
					out.WriteString(a.rawVal)
					out.WriteByte(a.quote)
				} else {
					out.WriteString(a.rawVal)
				}
			}
		}
		out.WriteString(trailing)
		out.WriteByte('>')
		i = pos

		// Inject proxy shim right after <head> (or <body> if no <head> existed in a full doc)
		if !shimInjected && !selfClosing && (lowerTag == "head" || lowerTag == "body") {
			out.WriteString(shimScript)
			shimInjected = true
		}

		// Handle raw-text elements: <style>...</style> and <script>...</script>
		if !selfClosing && (lowerTag == "style" || lowerTag == "script") {
			closeIdx := findClosingRawTag(s, i, lowerTag)
			if closeIdx < 0 {
				// Unterminated raw tag: emit remainder verbatim
				out.WriteString(s[i:])
				break
			}
			inner := s[i:closeIdx]
			if lowerTag == "style" {
				out.WriteString(rewriteProxyCSS(inner, proxyPrefix, baseURL))
			} else {
				switch scriptType {
				case "", "module", "text/javascript", "application/javascript", "application/x-javascript":
					out.WriteString(rewriteProxyJS(inner, proxyPrefix, baseURL))
				case "importmap":
					out.WriteString(rewriteProxyImportMapJSON(inner, proxyPrefix, baseURL))
				default:
					// application/json, application/ld+json, text/template, etc. -> leave untouched
					out.WriteString(inner)
				}
			}
			i = closeIdx
		}
	}

	// Fallback: if full document somehow lacked <head> and <body>, prepend shim safely.
	if !shimInjected && shimScript != "" {
		return []byte(shimScript + out.String())
	}
	return []byte(out.String())
}

// extractProxyRefererIDs parses a same-origin Referer URL pointing at
// /api/v1/stacks/{stackID}/links/{linkID}/proxy/... and returns (stackID, linkID, true).
func extractProxyRefererIDs(referer, reqHost, forwardedHost string) (string, string, bool) {
	ref := strings.TrimSpace(referer)
	if ref == "" {
		return "", "", false
	}
	ru, err := url.Parse(ref)
	if err != nil || ru.Host == "" {
		return "", "", false
	}
	hostMatch := strings.EqualFold(ru.Host, strings.TrimSpace(reqHost))
	if !hostMatch && strings.TrimSpace(forwardedHost) != "" {
		firstFH := strings.TrimSpace(strings.Split(forwardedHost, ",")[0])
		hostMatch = strings.EqualFold(ru.Host, firstFH)
	}
	if !hostMatch {
		return "", "", false
	}

	const prefix = "/api/v1/stacks/"
	if !strings.HasPrefix(ru.Path, prefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(ru.Path, prefix)
	parts := strings.Split(rest, "/")
	// Expected: {stackID} / links / {linkID} / proxy [ / ... ]
	if len(parts) < 4 || parts[1] != "links" || parts[3] != "proxy" || parts[0] == "" || parts[2] == "" {
		return "", "", false
	}
	stackID, err1 := url.PathUnescape(parts[0])
	linkID, err2 := url.PathUnescape(parts[2])
	if err1 != nil || err2 != nil || stackID == "" || linkID == "" {
		return "", "", false
	}
	return stackID, linkID, true
}

// tryHandleProxyRefererFallback intercepts escaped root-relative subresource
// requests (e.g. /assets/..., /_next/..., /api/...) originating from an active
// proxied weblink tab and routes them through the authenticated weblink proxy
// instead of serving PierWard's SPA index.html.
func (s *Server) tryHandleProxyRefererFallback(w http.ResponseWriter, r *http.Request) bool {
	if strings.HasPrefix(r.URL.Path, "/api/v1/") {
		return false
	}
	stackID, linkID, ok := extractProxyRefererIDs(r.Header.Get("Referer"), r.Host, r.Header.Get("X-Forwarded-Host"))
	if !ok {
		return false
	}
	u, authed := s.authenticateRequest(r)
	if !authed {
		return false
	}
	ctx := context.WithValue(r.Context(), ctxKeyUser{}, u)
	r = r.WithContext(ctx)

	proxyPrefix := "/api/v1/stacks/" + url.PathEscape(stackID) + "/links/" + url.PathEscape(linkID) + "/proxy"

	// Top-level document navigations (e.g. window.location.href = "/strategien")
	// redirect back under proxyPrefix so the browser URL stays cleanly scoped.
	if r.Method == http.MethodGet && strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Mode")), "navigate") {
		target := proxyPrefix + r.URL.Path
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
		return true
	}

	s.proxyStackWeblinkRequest(w, r, stackID, linkID, r.URL.Path, true)
	return true
}

const maxPlainHTTPToHTTPSProbeBytes = 4096

func weblinkSchemeCacheKey(stackID, linkID, rawURL string) string {
	return stackID + "|" + linkID + "|" + rawURL
}

func (s *Server) getWeblinkSchemeOverride(key string) (string, bool) {
	s.weblinkSchemeMu.RLock()
	defer s.weblinkSchemeMu.RUnlock()
	if s.weblinkSchemeOverrides == nil {
		return "", false
	}
	v, ok := s.weblinkSchemeOverrides[key]
	return v, ok
}

func (s *Server) setWeblinkSchemeOverride(key, scheme string) {
	s.weblinkSchemeMu.Lock()
	defer s.weblinkSchemeMu.Unlock()
	if s.weblinkSchemeOverrides == nil {
		s.weblinkSchemeOverrides = make(map[string]string)
	}
	s.weblinkSchemeOverrides[key] = scheme
}

func (s *Server) deleteWeblinkSchemeOverride(key string) {
	s.weblinkSchemeMu.Lock()
	defer s.weblinkSchemeMu.Unlock()
	delete(s.weblinkSchemeOverrides, key)
}

func (s *Server) clearWeblinkSchemeOverridesForStack(stackID string) {
	prefix := stackID + "|"
	s.weblinkSchemeMu.Lock()
	defer s.weblinkSchemeMu.Unlock()
	for k := range s.weblinkSchemeOverrides {
		if strings.HasPrefix(k, prefix) {
			delete(s.weblinkSchemeOverrides, k)
		}
	}
}

func isHTTPSOnPlainHTTPPortError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "http: server gave http response to https client") ||
		strings.Contains(msg, "tls: first record does not look like a tls handshake") ||
		strings.Contains(msg, "tls: oversized record received")
}

func isHTTPOnHTTPSPortError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "malformed http response") &&
		(strings.Contains(msg, "\x15\x03") || strings.Contains(msg, `\x15\x03`)) {
		return true
	}
	return strings.Contains(msg, "http/1.x transport connection broken: malformed http response")
}

func isPlainHTTPToHTTPSStatus400(statusCode int, body []byte) bool {
	if statusCode != http.StatusBadRequest || len(body) > maxPlainHTTPToHTTPSProbeBytes {
		return false
	}
	msg := strings.ToLower(string(body))
	return strings.Contains(msg, "the plain http request was sent to https port") ||
		strings.Contains(msg, "client sent an http request to an https server") ||
		strings.Contains(msg, "speaking plain http to an ssl-enabled server port")
}

func (s *Server) proxyStackWeblinkRequest(w http.ResponseWriter, r *http.Request, id, linkID, rest string, absoluteUpstreamPath bool) {
	st, err := s.store.GetStack(r.Context(), id)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Stack not found", nil)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "DB_ERROR", err.Error(), nil)
		return
	}

	var targetLink *StackWeblink
	for i := range st.Weblinks {
		if st.Weblinks[i].ID == linkID {
			targetLink = &st.Weblinks[i]
			break
		}
	}
	if targetLink == nil {
		writeError(w, http.StatusNotFound, "WEBLINK_NOT_FOUND", "Weblink not found", nil)
		return
	}

	baseURL, err := url.Parse(targetLink.URL)
	if err != nil || (baseURL.Scheme != "http" && baseURL.Scheme != "https") || baseURL.Host == "" {
		writeError(w, http.StatusBadRequest, "INVALID_WEBLINK_URL", "Invalid weblink target URL", nil)
		return
	}

	proxyPrefix := "/api/v1/stacks/" + url.PathEscape(st.ID) + "/links/" + url.PathEscape(linkID) + "/proxy"

	targetURL := *baseURL
	basePath := strings.TrimRight(baseURL.Path, "/")
	if absoluteUpstreamPath {
		if rest == "" {
			targetURL.Path = "/"
		} else if strings.HasPrefix(rest, "/") {
			targetURL.Path = rest
		} else {
			targetURL.Path = "/" + rest
		}
	} else {
		if rest != "" {
			targetURL.Path = basePath + "/" + strings.TrimLeft(rest, "/")
		} else if baseURL.Path == "" {
			targetURL.Path = "/"
		}
	}
	if r.URL.RawQuery != "" {
		targetURL.RawQuery = r.URL.RawQuery
	} else if rest != "" {
		targetURL.RawQuery = ""
	}

	const maxProxyReqBody = 16 * 1024 * 1024
	var reqBody []byte
	if r.Body != nil {
		reqBody, err = io.ReadAll(io.LimitReader(r.Body, maxProxyReqBody+1))
		if err != nil {
			writeError(w, http.StatusBadRequest, "READ_BODY_FAILED", err.Error(), nil)
			return
		}
		if len(reqBody) > maxProxyReqBody {
			writeError(w, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "Request body exceeds 16 MB limit", nil)
			return
		}
	}

	acceptLower := strings.ToLower(r.Header.Get("Accept"))
	skipConditionalCache := strings.Contains(acceptLower, "text/html") || strings.Contains(acceptLower, "text/css")
	isHTTPS := isRequestHTTPS(r)
	flusher, _ := w.(http.Flusher)

	configuredScheme := strings.ToLower(baseURL.Scheme)
	cacheKey := weblinkSchemeCacheKey(st.ID, linkID, targetLink.URL)
	activeScheme := configuredScheme
	usedCachedOverride := false
	if ov, ok := s.getWeblinkSchemeOverride(cacheKey); ok && (ov == "http" || ov == "https") {
		activeScheme = ov
		usedCachedOverride = true
	}

	attemptProxy := func(scheme string) (retryScheme string, failedBeforeWrite bool, callErr error) {
		attemptBase := *baseURL
		attemptBase.Scheme = scheme
		attemptTarget := targetURL
		attemptTarget.Scheme = scheme

		fwdHeaders := make(map[string][]string)
		for k, vals := range r.Header {
			if isHopByHopHTTPHeader(k) {
				continue
			}
			// Omit Accept-Encoding so the Agent's http.Transport automatically requests
			// gzip and transparently decompresses responses for clean HTML/CSS/JS rewriting.
			if strings.EqualFold(k, "Accept-Encoding") {
				continue
			}
			if skipConditionalCache && (strings.EqualFold(k, "If-None-Match") || strings.EqualFold(k, "If-Modified-Since")) {
				continue
			}
			if strings.EqualFold(k, "Cookie") {
				filtered := stripSessionCookieHeader(vals)
				if len(filtered) > 0 {
					fwdHeaders[k] = filtered
				}
				continue
			}
			if strings.EqualFold(k, "Origin") && len(vals) > 0 {
				fwdHeaders[k] = []string{rewriteProxyOriginHeader(vals[0], r.Host, &attemptBase)}
				continue
			}
			if strings.EqualFold(k, "Referer") && len(vals) > 0 {
				fwdHeaders[k] = []string{rewriteProxyRefererHeader(vals[0], proxyPrefix, &attemptBase)}
				continue
			}
			fwdHeaders[k] = append([]string(nil), vals...)
		}

		headReceived := false
		headWritten := false

		var respHead protocol.AgentHTTPHeadPayload
		var rewriteKind proxyRewriteKind
		var contentEncoding string
		var buf bytes.Buffer
		buffering := false
		probeHTTP400 := false

		writeResponseHead := func(head protocol.AgentHTTPHeadPayload, rewritten bool, rewrittenKind proxyRewriteKind, newLen int) {
			headWritten = true
			for k, vals := range head.Headers {
				if isHopByHopHTTPHeader(k) || strings.EqualFold(k, "Content-Length") {
					continue
				}
				if rewritten {
					if strings.EqualFold(k, "Content-Encoding") || strings.EqualFold(k, "ETag") {
						continue
					}
					if rewrittenKind == proxyRewriteHTML &&
						(strings.EqualFold(k, "Content-Security-Policy") || strings.EqualFold(k, "Content-Security-Policy-Report-Only")) {
						continue
					}
				}
				if strings.EqualFold(k, "Location") && len(vals) > 0 {
					w.Header().Set("Location", rewriteProxyURL(vals[0], proxyPrefix, &attemptBase))
					continue
				}
				if strings.EqualFold(k, "Refresh") && len(vals) > 0 {
					w.Header().Set("Refresh", rewriteProxyRefresh(vals[0], proxyPrefix, &attemptBase))
					continue
				}
				if strings.EqualFold(k, "Set-Cookie") {
					for _, v := range vals {
						if rwCookie, keep := rewriteProxySetCookie(v, proxyPrefix, isHTTPS); keep {
							w.Header().Add("Set-Cookie", rwCookie)
						}
					}
					continue
				}
				for _, v := range vals {
					w.Header().Add(k, v)
				}
			}
			if rewritten && newLen >= 0 {
				w.Header().Set("Content-Length", strconv.Itoa(newLen))
			}
			w.WriteHeader(head.StatusCode)
		}

		pErr := s.agents.ProxyHTTPToAgent(
			r.Context(),
			st.AgentID,
			protocol.AgentHTTPRequestPayload{
				Method:    r.Method,
				TargetURL: attemptTarget.String(),
				Headers:   fwdHeaders,
				Body:      reqBody,
			},
			func(head protocol.AgentHTTPHeadPayload) error {
				headReceived = true
				respHead = head
				var ct string
				for k, vals := range head.Headers {
					if len(vals) == 0 {
						continue
					}
					if strings.EqualFold(k, "Content-Type") {
						ct = vals[0]
					} else if strings.EqualFold(k, "Content-Encoding") {
						contentEncoding = vals[0]
					}
				}
				noBodyStatus := (head.StatusCode >= 100 && head.StatusCode < 200) ||
					head.StatusCode == http.StatusNoContent ||
					head.StatusCode == http.StatusNotModified
				rewriteKind = detectProxyRewriteKind(ct)
				if r.Method != http.MethodHead && !noBodyStatus && scheme == "http" && head.StatusCode == http.StatusBadRequest {
					probeHTTP400 = true
					buffering = rewriteKind != proxyRewriteNone
					return nil
				}
				if r.Method != http.MethodHead && !noBodyStatus && rewriteKind != proxyRewriteNone {
					buffering = true
					return nil
				}
				writeResponseHead(head, false, proxyRewriteNone, -1)
				return nil
			},
			func(chunk []byte) error {
				if probeHTTP400 {
					if buf.Len()+len(chunk) <= maxPlainHTTPToHTTPSProbeBytes {
						_, _ = buf.Write(chunk)
						return nil
					}
					// Body exceeds 400-probe threshold: cannot be a tiny plain-HTTP-to-HTTPS error.
					probeHTTP400 = false
					if buffering {
						if buf.Len()+len(chunk) <= maxProxyRewriteBodyBytes {
							_, _ = buf.Write(chunk)
							return nil
						}
						buffering = false
					}
					writeResponseHead(respHead, false, proxyRewriteNone, -1)
					if buf.Len() > 0 {
						if _, wErr := w.Write(buf.Bytes()); wErr != nil {
							return wErr
						}
						buf.Reset()
					}
				} else if buffering {
					if buf.Len()+len(chunk) <= maxProxyRewriteBodyBytes {
						_, _ = buf.Write(chunk)
						return nil
					}
					// Exceeds rewrite buffer limit: flush raw bytes as-is and stream the rest.
					buffering = false
					writeResponseHead(respHead, false, proxyRewriteNone, -1)
					if buf.Len() > 0 {
						if _, wErr := w.Write(buf.Bytes()); wErr != nil {
							return wErr
						}
						buf.Reset()
					}
				}
				if _, wErr := w.Write(chunk); wErr != nil {
					return wErr
				}
				if flusher != nil {
					flusher.Flush()
				}
				return nil
			},
		)
		if pErr != nil {
			if !headWritten {
				if scheme == "https" && isHTTPSOnPlainHTTPPortError(pErr) {
					return "http", true, pErr
				}
				if scheme == "http" && isHTTPOnHTTPSPortError(pErr) {
					return "https", true, pErr
				}
				if usedCachedOverride && scheme != configuredScheme {
					return configuredScheme, true, pErr
				}
				return "", true, pErr
			}
			return "", false, pErr
		}

		if (buffering || probeHTTP400) && headReceived && !headWritten {
			rawBody := buf.Bytes()
			decoded, ok := decompressProxyBody(rawBody, contentEncoding)
			if probeHTTP400 {
				checkBody := rawBody
				if ok {
					checkBody = decoded
				}
				if isPlainHTTPToHTTPSStatus400(respHead.StatusCode, checkBody) {
					return "https", true, nil
				}
			}
			if !buffering || !ok {
				// Non-rewritable response or decompression failure: pass through untouched.
				writeResponseHead(respHead, false, proxyRewriteNone, -1)
				_, _ = w.Write(rawBody)
				return "", false, nil
			}
			var rewritten []byte
			switch rewriteKind {
			case proxyRewriteHTML:
				rewritten = rewriteProxyHTML(decoded, proxyPrefix, &attemptBase)
			case proxyRewriteCSS:
				rewritten = []byte(rewriteProxyCSS(string(decoded), proxyPrefix, &attemptBase))
			case proxyRewriteJS:
				rewritten = []byte(rewriteProxyJS(string(decoded), proxyPrefix, &attemptBase))
			default:
				rewritten = decoded
			}
			writeResponseHead(respHead, true, rewriteKind, len(rewritten))
			_, _ = w.Write(rewritten)
		}
		return "", false, nil
	}

	retryScheme, failedBeforeWrite, callErr := attemptProxy(activeScheme)
	if retryScheme != "" && retryScheme != activeScheme {
		if usedCachedOverride && retryScheme == configuredScheme {
			s.deleteWeblinkSchemeOverride(cacheKey)
		}
		_, retryFailedBeforeWrite, retryErr := attemptProxy(retryScheme)
		if retryErr == nil {
			if retryScheme != configuredScheme {
				s.setWeblinkSchemeOverride(cacheKey, retryScheme)
			} else {
				s.deleteWeblinkSchemeOverride(cacheKey)
			}
			return
		}
		failedBeforeWrite = retryFailedBeforeWrite
		callErr = retryErr
	}
	if callErr != nil && failedBeforeWrite {
		writeError(w, http.StatusBadGateway, "PROXY_TUNNEL_FAILED", callErr.Error(), nil)
	}
}
