package proto

// AnswerApp names the app that takes a card's answer when Persona cannot give it (Interaction.AnswerIn).
type AnswerApp string

// AnswerAppOrca is Orca, on the computer or in its phone app: since 1.4.321 it takes the answer to a chat's request from
// nobody else (docs/integrations/orca.md "Requests only Orca takes the answer to").
const AnswerAppOrca AnswerApp = "orca"

// AnsweredElsewhere reports whether ix is a card to read: another app takes its answer, and nobody can give it here,
// neither the owner nor the assistant. It stays the owner's until it was answered there.
func (ix Interaction) AnsweredElsewhere() bool { return ix.TerminalOnly && ix.AnswerIn != "" }
