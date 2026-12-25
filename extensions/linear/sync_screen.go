package main

import (
	"math"
	"regexp"
	"strings"
	"unicode"
)

// What leaves Persona is screened first. The checks err on the side of holding a text back:
// the owner sees which to-do was held and can reword it.
var screens = []*regexp.Regexp{
	// Keys and tokens by their published shapes.
	regexp.MustCompile(`(?i)\b(?:sk|pk|rk)[-_][a-z0-9_-]{12,}`),
	regexp.MustCompile(`\b(?:gh[pousr]_|github_pat_|glpat-|lin_(?:api|oauth)_|xox[abeprs]-|npm_|hf_|AIza|whsec_|GOCSPX-|ya29\.|shpat_|dop_v1_)[A-Za-z0-9_-]{8,}`),
	regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{12,}`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{4,}`),
	regexp.MustCompile(`\b\d{8,}:[A-Za-z0-9_-]{20,}`),
	regexp.MustCompile(`-----BEGIN `),
	// A word for a secret followed by one: "password: x", "密码为 x", "password hunter2".
	regexp.MustCompile(secretWords + `\s*(?:[:=：＝]|是|为|為|は)\s*\S`),
	regexp.MustCompile(`(?:验证码|授权码|暗証番号)\s*[(（【「\[]?\s*\d{4,}`),
	// Four digits may be a year, if words go on after them.
	regexp.MustCompile(`(?:密码|口令|パスワード)\s*[(（【「\[]?\s*(?:\d{5,}|[03-9]\d{3}|1[0-8]\d\d|2[1-9]\d\d|\d{4}\s*(?:$|[)）】」\],，。;；、]))`),
	regexp.MustCompile(`\bPIN(?:\s*(?:码|碼|code|is|是|为|:|：))?\s*[(（\[]?\s*\d{4,8}\b|(?i:\bpin\s*(?:code|is|:|：|码)\s*[(（\[]?\s*\d{4,8}\b)`),
	regexp.MustCompile(secretWords + `\s+[a-z]{4} [a-z]{4} [a-z]{4} [a-z]{4}\b`),
	regexp.MustCompile(`(?i)\bbearer\s+[a-z0-9._~+/-]{12,}`),
	// Numbers: four digits after a word for a password unless they read as a year, eight after a
	// word that also names other things.
	regexp.MustCompile(`(?i)(?:password|passwd|passphrase|passcode|\bpwd\b)(?:\s+is\s+|\s*[(（【「\[]\s*|\s+)(?:\d{5,}|[03-9]\d{3}|1[0-8]\d\d|2[1-9]\d\d)\b`),
	regexp.MustCompile(`(?i)(?:\bsecret|\btoken|api[ _-]?key|bearer|密钥|令牌)(?:\s+is\s+|\s*[(（【「\[]\s*|\s*)\d{8,}\b`),
	// Local paths, also as host:/path and C:/path.
	regexp.MustCompile(`(?:^|[^A-Za-z0-9_./:])(?:~|\.{1,2})?/(?:home|Users|root|etc|var|tmp|opt|mnt|usr|srv|private|Volumes|workspace|data)(?:/|\b)`),
	regexp.MustCompile(`(?:^|[^A-Za-z0-9_./:])/(?:Applications|Library|System|media|nix|proc|sys|run|dev|boot|bin|sbin|lib|snap)/\S`),
	regexp.MustCompile(`(?:^|[^A-Za-z0-9_])~/\S`),
	regexp.MustCompile(`\b[A-Za-z0-9_.-]+:/[^/\s]`),
	regexp.MustCompile(`(?i)\b[a-z]:\\\S`),
	regexp.MustCompile(`\\\\[A-Za-z0-9._-]+\\`),
	regexp.MustCompile(`(?i)\bfile://`),
	// Computers and private addresses. A bare nickname cannot be told from a word.
	regexp.MustCompile(`\b(?:10|127)(?:\.\d{1,3}){3}\b|\b192\.168(?:\.\d{1,3}){2}\b|\b172\.(?:1[6-9]|2\d|3[01])(?:\.\d{1,3}){2}\b|\b169\.254(?:\.\d{1,3}){2}\b|\b100\.(?:6[4-9]|[7-9]\d|1[01]\d|12[0-7])(?:\.\d{1,3}){2}\b`),
	regexp.MustCompile(`(?i)\b(?:f[cd][0-9a-f]{2}|fe80):[0-9a-f:]+|(?:^|[\s\[(])::1\b`),
	regexp.MustCompile(`(?i)\blocalhost\b|\b[a-z0-9-]+\.(?:local|lan|internal|intranet|corp|home\.arpa|ts\.net)\b`),
	regexp.MustCompile(`(?i)://[a-z0-9_-]+(?::\d+)?(?:[/\s]|$)`),
	regexp.MustCompile(`(?i)\b[a-z][a-z0-9]*[-0-9][a-z0-9-]*:\d{2,5}\b`),
	regexp.MustCompile(`(?i)\bssh\s+(?:-\S+\s+)*[a-z_][\w.@]*[-\d.@][\w.@-]*`),
	regexp.MustCompile(`(?i)(?:^|\s)[a-z_][a-z0-9_-]*@[a-z0-9-]+(?::|\s|$)`),
	regexp.MustCompile(`(?i)://[^/\s:@]+:[^/\s@]+@`),
	// Persona's own identifiers and machinery, and chat identifiers.
	regexp.MustCompile(`(?i)persona://|</?persona-|\b(?:todo|plan|dec|ix|sess|session|conv)_[0-9a-f]{8,}\b`),
	regexp.MustCompile(`\b(?:oc|om|omt|ou|on|cli)_[0-9a-z]{8,}\b`),
	regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`),
}

const secretWords = `(?i)(?:password|passwd|passphrase|passcode|\bpwd\b|secret|token|api[ _-]?key|bearer|密码|口令|密钥|令牌|验证码|授权码|パスワード|暗証番号)`

// secretValue finds what stands where a secret would: after a word for one, "is" or a bracket.
var secretValue = regexp.MustCompile(secretWords + `(?:\s+is\s+|\s*[(（\[【「『"'“‘<]\s*|\s*)([!-~]{4,})`)

// notSecret are terms that look like a mix of letters and digits but name a method.
var notSecret = regexp.MustCompile(`(?i)^(?:base(?:32|58|64)|oauth\d|sha-?\d+|md5|utf-?\d+|ed25519|argon2|x509|ipv\d|\dfa|p256|rs256|es256|hs256|web3|k8s|i18n)\b`)

var longWord = regexp.MustCompile(`[A-Za-z0-9+/_=-]{24,}`)

// mayLeave reports whether a text holds nothing that must stay in Persona.
func mayLeave(text string) bool {
	for _, re := range screens {
		if re.MatchString(text) {
			return false
		}
	}
	for _, m := range secretValue.FindAllStringSubmatch(text, -1) {
		if v := m[1]; strings.ContainsFunc(v, unicode.IsDigit) && strings.ContainsFunc(v, unicode.IsLetter) && !notSecret.MatchString(v) {
			return false
		}
	}
	for _, w := range longWord.FindAllString(text, -1) {
		if randomLooking(w) {
			return false
		}
	}
	return true
}

// randomLooking tells an unbroken key from a long name: letters and digits mixed, with little
// repetition.
func randomLooking(w string) bool {
	var digits, letters int
	count := map[rune]int{}
	for _, r := range w {
		count[r]++
		switch {
		case unicode.IsDigit(r):
			digits++
		case unicode.IsLetter(r):
			letters++
		}
	}
	if digits < 3 || letters < 3 {
		return false
	}
	n, h := float64(len(w)), 0.0
	for _, c := range count {
		p := float64(c) / n
		h -= p * math.Log2(p)
	}
	return h > 3.3
}

const (
	syncTitleMost = 255 // Linear's title limit
	syncNoteMost  = 280
)

// oneLine is text as a single line without control or invisible formatting characters.
func oneLine(text string) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return ' '
		}
		if unicode.Is(unicode.Cf, r) && r != '\u200d' { // the joiner is part of emoji
			return -1
		}
		return r
	}, text)
	return strings.Join(strings.Fields(text), " ")
}

// syncTitle is a title as both sides are compared by and as it is written to either.
func syncTitle(text string) string { return clipText(oneLine(text), syncTitleMost) }

// syncNote is the short note that may go with a personal to-do: its first paragraph, or
// nothing when any part of the notes must stay in Persona.
func syncNote(notes string) string {
	if !mayLeave(notes) {
		return ""
	}
	first, _, _ := strings.Cut(strings.ReplaceAll(strings.TrimSpace(notes), "\r\n", "\n"), "\n\n")
	return clipText(oneLine(first), syncNoteMost)
}
