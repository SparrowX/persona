package jsoncut

import (
	"strings"
	"testing"
)

// BenchmarkString: one string of an answer passed, by the table and by the switch it replaced (stringBySwitch), for
// English prose and for Chinese (three bytes a character, none of them one String looks at).
func BenchmarkString(b *testing.B) {
	for _, text := range []struct{ name, s string }{
		{"ascii", strings.Repeat("The quarterly report is ready for review, see section 4.2 (draft). ", 16)},
		{"cjk", strings.Repeat("季度报告已经可以审阅，请看第四节的草稿。", 24)}, // i18n-ignore: benchmark input
	} {
		body := []byte(`"` + text.s + `",`)
		for _, walk := range []struct {
			name string
			f    func([]byte, int) (int, bool, bool)
		}{{"table", String}, {"switch", stringBySwitch}} {
			b.Run(text.name+"/"+walk.name, func(b *testing.B) {
				b.SetBytes(int64(len(body)))
				for b.Loop() {
					if end, _, _ := walk.f(body, 0); end != len(body)-1 {
						b.Fatalf("ended at %d of %d", end, len(body))
					}
				}
			})
		}
	}
}
