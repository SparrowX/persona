{{- $user := "用户：" -}}
{{- $assistant := "助手：" -}}
{{- if eq .Language "日本語" -}}
{{- $user = "ユーザー：" -}}
{{- $assistant = "アシスタント：" -}}
{{- else if .Language -}}
{{- $user = "User:" -}}
{{- $assistant = "Assistant:" -}}
{{- end -}}
{{if .Source}}{{if eq .Language "日本語"}}（この会話はアプリの外から開始されました。拡張機能が付けた「{{.Source}}」は参考にとどめ、会話で取り組む内容をタイトルにしてください。）{{else if .Language}}(This conversation was opened outside the app. Its extension called it “{{.Source}}”. Use that only as a hint and name the work this conversation is about.){{else}}（这段对话不是在 App 里开的。开它的扩展管它叫「{{.Source}}」，只作参考：标题照样写这段对话要做的那件事。）{{end}}

{{end}}{{range $index, $turn := .Exchanges}}{{if $index}}

{{end}}{{$user}}{{if $turn.User}}
{{$turn.User}}{{end}}{{range $turn.Contexts}}

<title-context{{with .Title}} title="{{attr .}}"{{end}}{{with .Source}} source="{{attr .}}"{{end}}>{{html .Excerpt}}</title-context>{{end}}{{if .Reply}}

{{$assistant}}
{{.Reply}}{{end}}{{end}}{{if .Retry}}

{{if eq .Language "日本語"}}{{if .TooLong}}（前の回答「{{.Retry}}」はトピックが長すぎます（{{.TooLong}}文字、上限{{.TopicMax}}文字。英数字、記号、空白も1文字）。短くして、もう一度答えてください。）{{else}}（前の回答「{{.Retry}}」は形式に合っていません。種類はシステム指示にある中国語の10種類から選び、トピックは{{.TopicMax}}文字以内にして、もう一度答えてください。）{{end}}{{else if .Language}}{{if .TooLong}}(The topic of the last answer “{{.Retry}}” is too long: {{.TooLong}} characters, limit {{.TopicMax}}, counting letters, digits, symbols and spaces. Shorten it and try again.){{else}}(The last answer “{{.Retry}}” did not match the format. Use one of the ten Chinese kinds in the system instructions and keep the topic within {{.TopicMax}} characters. Try again.){{end}}{{else}}{{if .TooLong}}（上一次回的「{{.Retry}}」主题太长：算 {{.TooLong}} 个字，最多 14 个字（英文字母、数字、符号、空格两个算一个字）。缩短后重新给一个。）{{else}}（上一次回的「{{.Retry}}」不合格式：类型只能是上面十个之一，主题不超过 14 个字。重新给一个。）{{end}}{{end}}{{end}}
