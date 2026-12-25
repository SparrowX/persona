{{with .Signals}} | signals={{join . ","}}{{end}}{{if gt .BodyBytes 0}} | body_bytes={{.BodyBytes}}{{end}}{{with .BodyPreview}} | body_preview={{printf "%q" .}}{{end}}
