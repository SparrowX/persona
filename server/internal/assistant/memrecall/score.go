package memrecall

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// MatchTier discrete levels rank recall relevance ahead of static entry Rank.
// Untyped constants keep this library package free of named primitive types.
const (
	MatchTierNone   = 0
	MatchTierBody   = 1 // Weak body-only substring match
	MatchTierMedium = 2 // Subject/facet substring hit or multi-term full match
	MatchTierStrong = 3 // Exact subject/facet hit or active project-scope match
)

// EnvRecallSNR controls the opt-in tiered SNR recall selector (Summary Gate,
// MatchTier 3/2/1, Tier 1 marginal cutoff / per-turn stop-loss, and dual-layer
// quotas). Unset or false values preserve legacy linear-score recall.
const EnvRecallSNR = "PERSONA_MEMRECALL_SNR"

// RecallSNREnabled reports whether getenv(EnvRecallSNR) opts into the tiered SNR
// recall selector ("1", "true", "on", "yes", case-insensitive). Passing nil or an
// unset/unrecognized value returns false so legacy recall remains the default.
func RecallSNREnabled(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(getenv(EnvRecallSNR))) {
	case "1", "true", "on", "yes":
		return true
	default:
		return false
	}
}

// shortFunctionWords excludes short English function words from being treated as
// standalone entities or technical identifiers in Tier 1 SNR gating.
var shortFunctionWords = map[string]bool{
	"am": true, "an": true, "as": true, "at": true, "be": true, "by": true,
	"do": true, "go": true, "he": true, "if": true, "in": true, "is": true,
	"it": true, "me": true, "my": true, "no": true, "of": true, "on": true,
	"or": true, "so": true, "to": true, "up": true, "us": true, "we": true,
	"all": true, "and": true, "any": true, "are": true, "but": true, "can": true,
	"did": true, "for": true, "get": true, "had": true, "has": true, "her": true,
	"him": true, "his": true, "how": true, "its": true, "let": true, "may": true,
	"new": true, "not": true, "now": true, "off": true, "old": true, "one": true,
	"our": true, "out": true, "own": true, "per": true, "put": true, "saw": true,
	"say": true, "see": true, "set": true, "she": true, "the": true, "too": true,
	"try": true, "two": true, "use": true, "via": true, "was": true, "way": true,
	"who": true, "why": true, "yes": true, "yet": true, "you": true,
}

// UniqueQueryTerms splits tag on whitespace, lowercases each term, and removes duplicates
// while preserving first-seen order.
func UniqueQueryTerms(tag string) []string {
	var out []string
	for _, t := range strings.Fields(strings.ToLower(tag)) {
		if t != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

// ScoreEntry counts query term hits across an entry's text, facet, tags, and categories
// without changing the existing recall scoring model.
func ScoreEntry(text, facet string, tags, categories, terms []string) (matched, subjectHits, exactSubjectHits int) {
	matched, subjectHits, exactSubjectHits, _ = ScoreEntryDetail(text, facet, tags, categories, terms)
	return matched, subjectHits, exactSubjectHits
}

// ScoreEntryDetail extends ScoreEntry by also reporting whether at least one matched
// query term is a >= 2-char standalone entity or technical identifier (for Tier 1
// zero-strong minimum SNR gating).
func ScoreEntryDetail(text, facet string, tags, categories, terms []string) (matched, subjectHits, exactSubjectHits int, discriminativeHit bool) {
	textLower := strings.ToLower(text)
	facetLower := strings.ToLower(facet)
	tagsLower := make([]string, len(tags))
	for i, v := range tags {
		tagsLower[i] = strings.ToLower(v)
	}
	catsLower := make([]string, len(categories))
	for i, v := range categories {
		catsLower[i] = strings.ToLower(v)
	}
	for _, term := range terms {
		inTag := false
		exactTag := false
		for _, v := range tagsLower {
			if strings.Contains(v, term) {
				inTag = true
				if v == term {
					exactTag = true
				}
			}
		}
		inFacet := facetLower != "" && strings.Contains(facetLower, term)
		inText := strings.Contains(textLower, term)
		inCat := false
		for _, v := range catsLower {
			if strings.Contains(v, term) {
				inCat = true
				break
			}
		}
		if inTag || inFacet || inText || inCat {
			matched++
			if inTag || inFacet {
				subjectHits++
			}
			if exactTag || facetLower == term {
				exactSubjectHits++
			}
			if !discriminativeHit && matchedDiscriminativeTerm(term, inText, inTag || inFacet || inCat, textLower) {
				discriminativeHit = true
			}
		}
	}
	return matched, subjectHits, exactSubjectHits, discriminativeHit
}

// ComputeMatchTier maps hit counts and project-scope match onto the 3-level discrete
// relevance ladder (MatchTierStrong > MatchTierMedium > MatchTierBody > MatchTierNone).
func ComputeMatchTier(matched, subjectHits, exactSubjectHits, termCount int, matchesProject bool) int {
	if exactSubjectHits > 0 || matchesProject {
		return MatchTierStrong
	}
	if subjectHits > 0 || (termCount >= 2 && matched == termCount) {
		return MatchTierMedium
	}
	if matched > 0 {
		return MatchTierBody
	}
	return MatchTierNone
}

// IsDiscriminativeTerm reports whether a lowercased query term qualifies as a >= 2-char
// standalone entity or technical identifier (filtering stopwords and short function words).
func IsDiscriminativeTerm(term string) bool {
	term = strings.ToLower(strings.TrimSpace(term))
	if term == "" || EntityStopwords[term] || shortFunctionWords[term] {
		return false
	}
	if isASCIIString(term) {
		if len(term) < 2 || !HasASCIILetter(term) {
			return false
		}
		if len(term) >= 3 {
			return true
		}
		// 2-byte ASCII terms qualify when they carry a digit or technical symbol (e.g. "v2", "s3").
		for i := 0; i < len(term); i++ {
			b := term[i]
			if (b >= '0' && b <= '9') || b == '-' || b == '_' || b == '.' || b == ':' || b == '/' {
				return true
			}
		}
		return false
	}
	return utf8.RuneCountInString(term) >= 2 && containsLetter(term)
}

func matchedDiscriminativeTerm(term string, inText, inStructured bool, textLower string) bool {
	if !IsDiscriminativeTerm(term) {
		return false
	}
	if isASCIIString(term) {
		if inText && MatchASCIIWholeWord(textLower, term) {
			return true
		}
		return inStructured
	}
	return inText || inStructured
}
