The owner handed you the collaboration pipeline for task {{.TaskID}}{{with .Title}} ({{printf "%q" .}}){{end}}. Continue it in place at stage {{.Number}}/{{.Total}} (stage_index={{.Index}}, stage_id={{.StageID}}, role={{.Role}}).{{with .Note}}
The owner added {{printf "%q" .}}{{end}}
Reply in {{or .Language "Simplified Chinese"}} unless the user requests another language.
