package memsrc

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strconv"
	"strings"
)

// Seg 4 RecallCatalog constants. The catalog is value-free: bucket names and
// counts / slugs only, never slot values, private summaries or sensitive
// category detail. It is purely additive inside the existing 3800 B content
// lock and shrinks before any correctness segment is touched.
const (
	Nucleus4KSeg4CatalogBytes    = 450
	Nucleus4KSeg4CatalogMinBytes = 120
	// Nucleus4KSeg4RankHigh/Low bracket the catalog after Seg 0-3 ranks.
	Nucleus4KSeg4RankHigh = 965
	Nucleus4KSeg4RankLow  = 961
	// RecallCatalogID is the stable synthetic candidate id.
	RecallCatalogID = "recall:catalog"
)

// RecallCatalogFingerprint returns a deterministic version token for the
// structured catalog data. It is used as a pool-view cache key component so a
// Publish-driven catalog change never reuses a stale cached room view.
func RecallCatalogFingerprint(d *RecallCatalogData) string {
	if d == nil {
		return ""
	}
	var b strings.Builder
	writeBuckets := func(prefix string, bs []CatalogBucket) {
		b.WriteString(prefix)
		for _, x := range bs {
			b.WriteString(x.Name)
			b.WriteByte(':')
			b.WriteString(strconv.Itoa(x.Count))
			b.WriteByte(',')
		}
		b.WriteByte(';')
	}
	writeBuckets("w", d.WorkflowBuckets)
	writeBuckets("t", d.ToolBuckets)
	for _, p := range d.TopProjects {
		b.WriteString(p)
		b.WriteByte(',')
	}
	b.WriteString("|pc=")
	b.WriteString(strconv.Itoa(d.ProjectCount))
	b.WriteString("|kp=")
	b.WriteString(strconv.Itoa(d.KeyPeopleCount))
	b.WriteString("|vs=")
	b.WriteString(strconv.Itoa(d.VerifiedStance))
	b.WriteString("|pd=")
	b.WriteString(strconv.Itoa(d.PortraitDims))
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:6])
}

// catalogTextFits renders data within textBudget and enforces the production
// leak guard. It returns "" when the rendered catalog is unsafe or too large.
func catalogTextFits(data RecallCatalogData, textBudget int) string {
	if textBudget < Nucleus4KSeg4CatalogMinBytes {
		return ""
	}
	text := RenderRecallCatalog(data, textBudget)
	if text == "" || len(text) > textBudget {
		return ""
	}
	if len(catalogLeakScan(text)) != 0 {
		return ""
	}
	return text
}

// RenderRecallCatalog builds the compact five-line value-free catalog. It
// always returns text within maxBytes when maxBytes >= MinBytes; for smaller
// budgets it emits the minimal top-level handles down to maxBytes; when
// maxBytes is zero or negative it returns "" (catalog omitted entirely).
func RenderRecallCatalog(data RecallCatalogData, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if maxBytes < Nucleus4KSeg4CatalogMinBytes {
		// Even the minimum handle set must fit; otherwise omit rather than
		// overflow the hard lock.
		minimal := minimalCatalog(data)
		if len(minimal) <= maxBytes {
			return minimal
		}
		return truncateCatalog(minimal, maxBytes)
	}

	full := buildFullCatalog(data)
	if len(full) <= maxBytes {
		return full
	}
	// Elastic shrink: drop optional detail rows / project slugs first, keeping
	// the top-level bucket handles and the expansion directive.
	shrunk := shrinkCatalog(data, maxBytes)
	if shrunk != "" {
		return shrunk
	}
	minimal := minimalCatalog(data)
	if len(minimal) <= maxBytes {
		return minimal
	}
	return truncateCatalog(minimal, maxBytes)
}

func buildFullCatalog(d RecallCatalogData) string {
	var b strings.Builder
	b.WriteString("[Catalog] workflows:")
	b.WriteString(formatBuckets(d.WorkflowBuckets, 6))
	b.WriteByte('\n')
	b.WriteString("[Catalog] tool-long-tail:")
	b.WriteString(formatBuckets(d.ToolBuckets, 4))
	b.WriteByte('\n')
	projects := d.TopProjects
	if len(projects) > 6 {
		projects = projects[:6]
	}
	b.WriteString("[Catalog] active-projects(top6):")
	if len(projects) == 0 {
		b.WriteString("none")
	} else {
		b.WriteString(strings.Join(projects, ","))
	}
	b.WriteString(" (total ")
	b.WriteString(strconv.Itoa(d.ProjectCount))
	b.WriteByte(')')
	b.WriteByte('\n')
	b.WriteString("[Catalog] people/stance: key-people(")
	b.WriteString(strconv.Itoa(d.KeyPeopleCount))
	b.WriteString(") verified-stance(")
	b.WriteString(strconv.Itoa(d.VerifiedStance))
	b.WriteString(") self-profile(")
	b.WriteString(strconv.Itoa(maxInt(d.PortraitDims, 10)))
	b.WriteString("d, expand-on-demand)")
	b.WriteByte('\n')
	b.WriteString("[Catalog] expand: recall matching workflow/tool/project/people handles via memory.recall; never invent slot values")
	return b.String()
}

func shrinkCatalog(d RecallCatalogData, maxBytes int) string {
	// Progressively remove the least important detail while preserving the
	// first two bucket handles and the expansion directive.
	variants := []func() string{
		func() string { return buildCatalogWithoutProjects(d) },
		func() string { return buildCatalogCompactBuckets(d, 3, 2) },
		func() string { return minimalCatalog(d) },
	}
	for _, v := range variants {
		s := v()
		if len(s) <= maxBytes {
			return s
		}
	}
	return ""
}

func buildCatalogWithoutProjects(d RecallCatalogData) string {
	var b strings.Builder
	b.WriteString("[Catalog] workflows:")
	b.WriteString(formatBuckets(d.WorkflowBuckets, 6))
	b.WriteByte('\n')
	b.WriteString("[Catalog] tool-long-tail:")
	b.WriteString(formatBuckets(d.ToolBuckets, 4))
	b.WriteByte('\n')
	b.WriteString("[Catalog] active-projects: ")
	b.WriteString(strconv.Itoa(d.ProjectCount))
	b.WriteString(" tracked")
	b.WriteByte('\n')
	b.WriteString("[Catalog] people/stance: people(")
	b.WriteString(strconv.Itoa(d.KeyPeopleCount))
	b.WriteString(") stance(")
	b.WriteString(strconv.Itoa(d.VerifiedStance))
	b.WriteString(") profile(on-demand)")
	b.WriteByte('\n')
	b.WriteString("[Catalog] expand via memory.recall handles; no slot values here")
	return b.String()
}

func buildCatalogCompactBuckets(d RecallCatalogData, wLimit, tLimit int) string {
	var b strings.Builder
	b.WriteString("[Catalog] workflows:")
	b.WriteString(formatBuckets(d.WorkflowBuckets, wLimit))
	b.WriteByte('\n')
	b.WriteString("[Catalog] tools:")
	b.WriteString(formatBuckets(d.ToolBuckets, tLimit))
	b.WriteByte('\n')
	b.WriteString("[Catalog] projects=")
	b.WriteString(strconv.Itoa(d.ProjectCount))
	b.WriteString(" people=")
	b.WriteString(strconv.Itoa(d.KeyPeopleCount))
	b.WriteString(" stance=")
	b.WriteString(strconv.Itoa(d.VerifiedStance))
	b.WriteByte('\n')
	b.WriteString("[Catalog] expand via memory.recall")
	return b.String()
}

func minimalCatalog(d RecallCatalogData) string {
	w := d.WorkflowBuckets
	t := d.ToolBuckets
	var wn, tn int
	for _, bk := range w {
		wn += bk.Count
	}
	for _, bk := range t {
		tn += bk.Count
	}
	return "[Catalog] handles: workflows(" + strconv.Itoa(wn) + ") tools(" + strconv.Itoa(tn) +
		") projects(" + strconv.Itoa(d.ProjectCount) + ") people(" + strconv.Itoa(d.KeyPeopleCount) +
		"); expand via memory.recall"
}

func formatBuckets(buckets []CatalogBucket, limit int) string {
	if len(buckets) == 0 {
		return "none"
	}
	cp := make([]CatalogBucket, len(buckets))
	copy(cp, buckets)
	sort.SliceStable(cp, func(i, j int) bool {
		if cp[i].Count != cp[j].Count {
			return cp[i].Count > cp[j].Count
		}
		return cp[i].Name < cp[j].Name
	})
	if len(cp) > limit {
		cp = cp[:limit]
	}
	parts := make([]string, 0, len(cp))
	for _, b := range cp {
		name := sanitizeCatalogToken(b.Name)
		if name == "" {
			continue
		}
		parts = append(parts, name+"("+strconv.Itoa(b.Count)+")")
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, " ")
}

// sanitizeCatalogToken strips anything that could carry a slot value or leak a
// private fragment. Bucket names come from closed enums / normalized families,
// but defense in depth keeps the catalog value-free.
func sanitizeCatalogToken(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 40 {
		return ""
	}
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			continue
		}
		return ""
	}
	return s
}

func truncateCatalog(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	if max > 3 {
		max -= 3
	}
	for max > 0 && s[max]&0xC0 == 0x80 {
		max--
	}
	return s[:max] + "..."
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// AppendRecallCatalogCandidate is the Candidate-level mirror of
// appendRecallCatalogSegment, used by the exit-trace compilation path so its
// standing ID set stays parity with the served memory.entries page.
func AppendRecallCatalogCandidate(cands []Candidate, data *RecallCatalogData) []Candidate {
	if data == nil {
		return cands
	}
	used := 0
	for _, c := range cands {
		used += len(c.Text) + residentOverhead
	}
	room := Nucleus4KContentBudgetBytes - used
	// The catalog candidate itself carries residentOverhead, so its text may
	// use only room-residentOverhead bytes.
	textBudget := room - residentOverhead
	if textBudget < Nucleus4KSeg4CatalogMinBytes {
		return cands
	}
	if textBudget > Nucleus4KSeg4CatalogBytes {
		textBudget = Nucleus4KSeg4CatalogBytes
	}
	text := catalogTextFits(*data, textBudget)
	if text == "" || len(text)+residentOverhead > room {
		return cands
	}
	return append(cands, Candidate{
		ID:     RecallCatalogID,
		Text:   text,
		Bucket: BucketProfile,
		Score:  Nucleus4KSeg4RankLow,
	})
}

// appendRecallCatalogSegment appends the value-free Seg 4 catalog as the final
// standing item. It is sized strictly from the unused content budget after
// Seg 0-3 are chosen, so it can never crowd or truncate a correctness segment.
// The catalog shrinks to fit; when fewer than MinBytes remain it is omitted
// (0 B). The input slice is returned unchanged when no catalog fits.
func appendRecallCatalogSegment(items []item, data *RecallCatalogData) []item {
	if data == nil {
		return items
	}
	used := 0
	for _, it := range items {
		t := it.text
		if t == "" && it.x != nil {
			t = it.x.Text
		}
		used += len(t) + residentOverhead
	}
	room := Nucleus4KContentBudgetBytes - used
	textBudget := room - residentOverhead
	if textBudget < Nucleus4KSeg4CatalogMinBytes {
		return items
	}
	if textBudget > Nucleus4KSeg4CatalogBytes {
		textBudget = Nucleus4KSeg4CatalogBytes
	}
	text := catalogTextFits(*data, textBudget)
	if text == "" || len(text)+residentOverhead > room {
		return items
	}
	ent := &Entry{
		ID:       RecallCatalogID,
		Text:     text,
		Status:   "active",
		Standing: true,
		Rank:     Nucleus4KSeg4RankLow,
	}
	return append(items, item{x: ent, standing: true, rank: Nucleus4KSeg4RankLow, text: text})
}

// catalogLeakScan reports whether rendered catalog text contains forbidden
// value-bearing patterns (URLs, emails, IPs, credentials, long free-text). It
// is a read-only guard reused by tests and the projection path.
func catalogLeakScan(text string) []string {
	var problems []string
	if ipRE.MatchString(text) {
		problems = append(problems, "ip_literal")
	}
	if strings.Contains(strings.ToLower(text), "http://") || strings.Contains(strings.ToLower(text), "https://") {
		problems = append(problems, "url")
	}
	if strings.Contains(text, "@") && strings.Contains(text, ".") {
		problems = append(problems, "email_like")
	}
	for _, p := range secretPatterns {
		if strings.Contains(strings.ToLower(text), p) {
			problems = append(problems, "secret_marker")
			break
		}
	}
	return problems
}
