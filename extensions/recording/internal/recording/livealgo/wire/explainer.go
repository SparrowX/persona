package wire

// ExplainerCandidate is one parsed concept explanation produced by the real-time explainer model.
type ExplainerCandidate struct {
	Term        string
	NormKey     string
	At          float64
	Clock       string
	Explanation string
}

// ExplanationID identifies one generated real-time explanation card.
type ExplanationID string

// ExplainerRef is a compact view of an already generated explanation passed as context to private Q&A.
type ExplainerRef struct {
	ID          ExplanationID
	Term        string
	At          float64
	Clock       string
	Explanation string
}

// PrivateAskTurn is one prior answered private Q&A turn included in subsequent private-ask context.
type PrivateAskTurn struct {
	Question string
	Answer   string
	RefTerm  string
}
