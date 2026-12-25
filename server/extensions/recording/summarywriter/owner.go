package summarywriter

import (
	"cmp"
	"strings"
	"time"
)

// ownerOf is whose times, words and evening the texts go by. A zero field means the default: UTC, the prompts' own
// name for the owner, Chinese, and 21:30.
type ownerOf struct {
	Zone     *time.Location
	Name     string
	Language string // of a recording that says none, or one there is no text for
	Evening  string // HH:MM, the evening routine's time, whether or not it is on
}

// Owner is the exported alias of what the host says of the owner.
type Owner = ownerOf

// WithOwnerFrom has the service ask for the owner each time: the user moves, or renames themselves, while it runs.
func WithOwnerFrom(f func() Owner) Option { return func(s *Service) { s.ownerFrom = f } }

func (s *Service) owner() Owner {
	var o Owner
	if s.ownerFrom != nil {
		o = s.ownerFrom()
	}
	o.Zone = cmp.Or(o.Zone, s.zone, time.UTC)
	o.Name = cmp.Or(o.Name, s.ownerName, "档案主人") // i18n-ignore: the prompts' own name for the owner
	o.Language = cmp.Or(o.Language, s.ownerLang)
	return o
}

// languageOf is the language m's texts are written in: its own, else the owner's.
func (s *Service) languageOf(m *Meta) string {
	for _, known := range []string{"zh", "en", "ja"} {
		if strings.HasPrefix(strings.ToLower(m.Language), known) {
			return m.Language
		}
	}
	return s.owner().Language
}
