package redaction

import (
	"bytes"
	"regexp"
	"strings"
)

// tokenPatterns match token-shaped strings that may appear in worker output but
// are not known to us as exact env/keychain values (defense in depth). They are
// anchored on secret context (known prefixes, auth headers, secret-named keys,
// PEM markers) so ordinary output — git SHAs, UUIDs, plain base64 payloads — is
// NOT blanket-redacted.
var tokenPatterns = []*regexp.Regexp{
	// JSON Web Tokens / opaque bearer tokens: three base64url segments.
	regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`),
	// Well-known provider key prefixes.
	regexp.MustCompile(`\bsk-[A-Za-z0-9]{16,}`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}`),
	regexp.MustCompile(`\bghp_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`\bgho_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{16,}`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{20,}`),
}

// authHeaderPattern redacts the WHOLE value of an Authorization header,
// including an optional scheme (Bearer/Token/Basic), so neither the scheme nor
// the opaque credential survives.
var authHeaderPattern = regexp.MustCompile(`(?i)(authorization)(\s*[:=]\s*)(bearer|token|basic)?(\s*)(\S+)`)

// bearerPattern redacts a standalone "Bearer <token>" not preceded by an
// Authorization key (handled above).
var bearerPattern = regexp.MustCompile(`(?i)(\bbearer\s+)([A-Za-z0-9._~+/=-]+)`)

// assignmentPattern redacts the value of a secret-named key/value pair. Compound
// keys (access_token / refresh_token) are listed explicitly so they match even
// though a bare \btoken\b would not.
var assignmentPattern = regexp.MustCompile(`(?i)(\b(?:access[_-]?token|refresh[_-]?token|token|secret|password|passwd|api[_-]?key|access[_-]?key|credential)\b["']?\s*[:=]\s*["']?)([^\s"']{8,})`)

// Structural fields do not depend on inventory membership or token length.
// Their suffixes provide context but are deliberately outside the masked group.
var urlIdentityPattern = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)([^/\s"'<>]+)@([^/\s"'<>]*)`)
var sshIdentityPattern = regexp.MustCompile(`(^|[\s(])('[^'\r\n]+'|"[^"\r\n]+"|[^\s/:"'<>]+)@(\[[^\]\r\n]+\]|[a-zA-Z0-9._-]+)(:|'s\s+password)`)
var sshDenialIdentityPattern = regexp.MustCompile(`(?i)^((?:(?:ssh|scp|fatal|debug[0-9]+):\s*)?)([^/:\r\n]+)@(\[[^\]\r\n]+\]|[a-z0-9._-]+)(:\s*Permission denied|'s\s+password:)`)
var authenticationIdentityPattern = regexp.MustCompile(`(?i)((?:authenticating to [^\r\n]+ as|authenticating as|authentication failed for)\s+)("[^"\r\n]*"|'[^'\r\n]*'|[^\s]+)`)
var sensitiveOperandPattern = regexp.MustCompile(`(?i)((?:--(?:password|passwd|token|secret|user|proxy-user)|-u|-c)(?:=|\s+))("[^"\r\n]*"|'[^'\r\n]*'|[^\s]+)`)
var shortAssignmentPattern = regexp.MustCompile(`(?i)(\b(?:access[_-]?token|refresh[_-]?token|token|secret|password|passwd|api[_-]?key|access[_-]?key|credential)["']?\s*[:=]\s*["']?)([^\s"'&]+)`)

// A BEGIN prefix enters conservative block state; a complete END closes it.
var pemEndPattern = regexp.MustCompile(`-----END [^-\r\n]+-----`)

const PolicyWindow = 64 << 10

// PatternPolicy observes ORIGINAL bytes, before exact or conservative masks.
// Its block state belongs to one source and survives record/flush boundaries.
type PatternPolicy struct {
	inPEM   bool
	pemTail string
}

func (p *PatternPolicy) cut(raw []byte, final bool) int {
	if final {
		return len(raw)
	}
	cut := bytes.LastIndexByte(raw, '\n') + 1
	if len(raw)-cut > PolicyWindow {
		cut = len(raw) - PolicyWindow + 16
		for _, marker := range []string{"-----BEGIN ", "-----END "} {
			for n := 1; n < len(marker) && n <= cut; n++ {
				if bytes.HasSuffix(raw[:cut], []byte(marker[:n])) {
					cut -= n
					break
				}
			}
		}
	}
	return cut
}
func (p *PatternPolicy) masks(raw []byte, cut int, final bool) [][2]int {
	var masks [][2]int
	for start := 0; start < cut; {
		end := bytes.IndexByte(raw[start:cut], '\n')
		if end < 0 {
			end = cut
		} else {
			end = start + end + 1
		}
		contentEnd := end
		if contentEnd > start && raw[contentEnd-1] == '\n' {
			contentEnd--
		}
		line := string(raw[start:contentEnd])
		context := p.pemTail + line
		if p.inPEM || strings.Contains(context, "-----BEGIN ") {
			p.inPEM = !pemEndPattern.MatchString(context)
			masks = append(masks, [2]int{start, contentEnd})
		} else {
			var folded policyLineFold
			for _, rule := range append(contextPolicyRules[:len(contextPolicyRules):len(contextPolicyRules)], structuralPolicyRules...) {
				if !rule.possible(line, &folded) {
					continue
				}
				for _, iv := range rule.pattern.FindAllStringSubmatchIndex(line, -1) {
					lo := iv[rule.group*2]
					hi := iv[1]
					if rule.pattern == urlIdentityPattern || rule.pattern == sshIdentityPattern || rule.pattern == sshDenialIdentityPattern {
						hi = iv[rule.group*2+1]
					}
					if rule.pattern == authHeaderPattern {
						lo = iv[5]
					} // include optional auth scheme/whitespace

					masks = append(masks, [2]int{start + lo, start + hi})
				}
			}
			for _, rule := range tokenPolicyRules {
				if !rule.possible(line, &folded) {
					continue
				}
				for _, iv := range rule.pattern.FindAllStringIndex(line, -1) {
					masks = append(masks, [2]int{start + iv[0], start + iv[1]})
				}
			}
			if final && end == cut && contentEnd == end {
				for n := 5; n < len("-----BEGIN ") && n <= len(line); n++ {
					if strings.HasSuffix(line, "-----BEGIN "[:n]) {
						masks = append(masks, [2]int{contentEnd - n, contentEnd})
					}
				}
			}
		}
		if contentEnd < end {
			context += "\n"
		}
		if p.inPEM {
			if len(context) > PolicyWindow {
				context = context[len(context)-PolicyWindow:]
			}
			p.pemTail = context
		} else {
			n := beginPrefixLen([]byte(context))
			p.pemTail = context[len(context)-n:]
		}
		start = end
	}
	return masks
}

// recordCut retains only an undecided BEGIN candidate. Literal carry may cut
// inside an already-observed candidate; retain its start so policy never loses
// original context to exact replacement. END candidates are already masked in
// block state; masks retains bounded original context across their chunks.
func (p *PatternPolicy) recordCut(raw []byte, cut int) int {
	const begin = "-----BEGIN "
	cut = min(cut, len(raw)-beginPrefixLen(raw))
	for offset := 0; offset < cut; {
		n := bytes.Index(raw[offset:], []byte(begin))
		if n < 0 {
			break
		}
		start := offset + n
		if start < cut && start+len(begin) > cut {
			cut = start
			break
		}
		offset = start + len(begin)
	}
	return cut
}

func beginPrefixLen(raw []byte) int {
	const begin = "-----BEGIN "
	longest := 0
	for n := 1; n < len(begin) && n <= len(raw); n++ {
		if bytes.HasSuffix(raw, []byte(begin[:n])) {
			longest = n
		}
	}
	return longest
}
