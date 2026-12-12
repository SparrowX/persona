{{if eq .Lang "en"}}Literal substring; use match_any or match_regex for alternatives.{{else if eq .Lang `ja`}}リテラル部分文字列。複数候補は match_any / match_regex。{{else}}字面量子串；多值用 match_any / match_regex。{{end}}
