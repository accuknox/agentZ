package agent

import (
	_ "embed"
	"text/template"
)

//go:embed prompts/system.md
var systemPrompt string

var systemTemplate = template.Must(template.New("system").Parse(systemPrompt))

type systemData struct {
	AgentName    string
	Base         bool
	General      bool
	Memory       bool
	Browser      bool
	Instructions bool
}
