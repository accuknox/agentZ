package steps

import (
	"fmt"
	"strings"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

// A summary shows the start of each step's result, within a budget for all of
// them, so a fan-out cannot flood a session.
const (
	resultSummary = 500
	SummaryBudget = 8 << 10
)

// Summary uses exact attempt IDs so a later retry cannot change what a notification refers to.
func Summary(ids []string, all []gatewayapi.RunStep) (string, []string) {
	byID := make(map[string]*gatewayapi.RunStep, len(all))
	for i := range all {
		byID[all[i].Id] = &all[i]
	}
	counts := map[gatewayapi.StepStatus]int{}
	for _, id := range ids {
		if step := byID[id]; step != nil {
			counts[step.Status]++
		}
	}
	var text strings.Builder
	fmt.Fprintf(&text, "<step-results>\n%d finished:", len(ids))
	states := []gatewayapi.StepStatus{
		gatewayapi.StepStatusSucceeded,
		gatewayapi.StepStatusFailed,
		gatewayapi.StepStatusCanceled,
	}
	for _, state := range states {
		if counts[state] > 0 {
			fmt.Fprintf(&text, " %d %s", counts[state], state)
		}
	}
	text.WriteByte('\n')
	budget := SummaryBudget
	names := make([]string, len(ids))
	for k, id := range ids {
		step := byID[id]
		if step == nil {
			names[k] = id
			fmt.Fprintf(&text, "- %s finished\n", id)
			continue
		}
		names[k] = step.Name
		if n := attempt(byID, step); n > 1 {
			names[k] = fmt.Sprintf("%s #%d", step.Name, n)
		}
		fmt.Fprintf(&text, "- %s [%s] %s", names[k], step.Status, id)
		if step.ExitCode != nil {
			fmt.Fprintf(&text, ", exit code %d", *step.ExitCode)
		}
		if step.Reason != nil {
			fmt.Fprintf(&text, ": %s", *step.Reason)
		}
		text.WriteString("\n")
		if len(step.Outputs) > 0 {
			outputs := make([]string, len(step.Outputs))
			for i, output := range step.Outputs {
				outputs[i] = id + "/" + output.Name
			}
			fmt.Fprintf(&text, "  outputs: %s\n", strings.Join(outputs, ", "))
		}
		if step.Result != nil {
			result := *step.Result
			switch {
			case budget <= 0:
				result = "not shown, use get_steps"
			case len(result) > min(resultSummary, budget):
				result = strings.ToValidUTF8(result[:min(resultSummary, budget)], "") + "... (truncated, use get_steps)"
			}
			budget -= len(result)
			fmt.Fprintf(&text, "  result: %s\n", result)
		}
	}
	text.WriteString("</step-results>")
	return text.String(), names
}

// attempt numbers step among the attempts of its name, which retry_of links.
func attempt(byID map[string]*gatewayapi.RunStep, step *gatewayapi.RunStep) int {
	n := 1
	for step.RetryOf != nil {
		previous := byID[*step.RetryOf]
		if previous == nil || previous.Name != step.Name {
			break
		}
		step = previous
		n++
	}
	return n
}
