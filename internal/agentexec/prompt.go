package agentexec

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"text/template"

	"k8s.io/utils/ptr"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

const (
	// ActorKey records the authenticated sender.
	ActorKey = "agentz.dev/actor"
	// InputKey links native messages to admitted inputs.
	InputKey = "agentz.dev/input-id"
	// UnprocessedStepsKey carries steps awaiting a participant reminder.
	UnprocessedStepsKey = "agentz.dev/unprocessed-steps"
	// ChatURLKey tells someone outside AgentZ where to open the chat in it.
	ChatURLKey = "agentz.dev/chat-url"
)

//go:embed workflow-notification.md
var workflowInstruction string

//go:embed attached-file.tmpl
var attachmentTemplate string

var attachment = template.Must(template.New("attached-file").Parse(attachmentTemplate))

// selected reports whether the session already uses the input's model and
// agent. OpenCode ignores a switch to the current ones.
func (in Input) selected(ctx context.Context, client gatewayapi.ClientWithResponsesInterface) bool {
	session, err := client.SessionGetWithResponse(ctx, in.Agent, in.Session)
	if err != nil || session.JSON200 == nil {
		return false
	}
	current, want := session.JSON200.Data, in.Content
	if current.Model == nil {
		return false
	}
	if current.Model.ProviderID != want.Model.ProviderID || current.Model.Id != want.Model.ModelID {
		return false
	}
	if ptr.Deref(current.Model.Variant, "default") != ptr.Deref(want.Variant, "default") {
		return false
	}
	return want.Agent == nil || current.Agent != nil && *current.Agent == *want.Agent
}

// A failed selection is safe to retry because it precedes the prompt POST.
func (in Input) selectModel(ctx context.Context, client gatewayapi.ClientWithResponsesInterface) (int, error) {
	content := in.Content
	selection := gatewayapi.SessionSwitchModelJSONRequestBody{
		Model: gatewayapi.OpencodeModelRef{
			Id:         content.Model.ModelID,
			ProviderID: content.Model.ProviderID,
			Variant:    content.Variant,
		},
	}
	model, err := client.SessionSwitchModelWithResponse(ctx, in.Agent, in.Session, selection)
	if err != nil {
		return 0, err
	}
	if model.StatusCode() != http.StatusNoContent {
		return rejection(model.StatusCode())
	}
	if content.Agent != nil {
		body := gatewayapi.SessionSwitchAgentJSONRequestBody{Agent: *content.Agent}
		agent, err := client.SessionSwitchAgentWithResponse(ctx, in.Agent, in.Session, body)
		if err != nil {
			return 0, err
		}
		if agent.StatusCode() != http.StatusNoContent {
			return rejection(agent.StatusCode())
		}
	}
	return 0, nil
}

func (in Input) send(ctx context.Context, client gatewayapi.ClientWithResponsesInterface) (int, error) {
	metadata := map[string]any{ActorKey: in.Actor, InputKey: in.ID.String()}
	if in.Synthetic {
		body := gatewayapi.SessionSyntheticJSONRequestBody{
			Id:       &in.MessageID,
			Text:     strings.TrimSpace(workflowInstruction) + "\n\n" + strings.TrimSpace(in.Content.Text),
			Delivery: &in.Delivery,
			Metadata: &metadata,
		}
		if len(in.StepIDs) > 0 {
			description := fmt.Sprintf("%d steps finished", len(in.StepIDs))
			if len(in.StepIDs) == 1 {
				description = "1 step finished"
			}
			body.Text = in.Content.Text
			body.Description = &description
			metadata["agentz.dev/steps"] = in.StepIDs
		}
		resp, err := client.SessionSyntheticWithResponse(ctx, in.Agent, in.Session, body)
		if err != nil {
			return 0, err
		}
		if resp.JSON200 != nil {
			data := resp.JSON200.Data
			sent := data.SessionID == in.Session && data.Payload.Text == body.Text
			if sent && in.matches(data.Id, data.Payload.Metadata) {
				return http.StatusOK, nil
			}
		}
		return rejection(resp.StatusCode())
	}
	content := in.Content
	var text strings.Builder
	for _, file := range content.Attachments {
		filePath, _ := json.Marshal("/home/agentz/" + file.Path)
		filename, _ := json.Marshal(file.Filename)
		mime, _ := json.Marshal(file.MediaType)
		file.Path, file.Filename, file.MediaType = string(filePath), string(filename), string(mime)
		if err := attachment.Execute(&text, file); err != nil {
			return 0, err
		}
		text.WriteString("\n\n")
	}
	text.WriteString(strings.TrimSpace(content.Text))
	if len(in.UnprocessedSteps) > 0 {
		metadata[UnprocessedStepsKey] = in.UnprocessedSteps
	}
	if len(content.Attachments) > 0 {
		metadata["agentz.dev/attachments"] = content.Attachments
	}
	body := gatewayapi.SessionPromptJSONRequestBody{
		Id:       &in.MessageID,
		Text:     text.String(),
		Delivery: &in.Delivery,
		Metadata: &metadata,
	}
	if content.Skills != nil {
		skills := make([]gatewayapi.OpencodePromptInputSkillAttachment, len(*content.Skills))
		for i, id := range *content.Skills {
			skills[i].Id = id
		}
		body.Skills = &skills
	}
	resp, err := client.SessionPromptWithResponse(ctx, in.Agent, in.Session, body)
	if err != nil {
		return 0, err
	}
	if resp.JSON200 != nil {
		data := resp.JSON200.Data
		sent := data.SessionID == in.Session && data.Payload.Text == body.Text
		if sent && in.matches(data.Id, data.Payload.Metadata) {
			return http.StatusOK, nil
		}
	}
	return rejection(resp.StatusCode())
}

func rejection(status int) (int, error) {
	if status >= http.StatusBadRequest && status < http.StatusInternalServerError {
		return status, nil
	}
	return 0, fmt.Errorf("%w: %d", ErrUncertain, status)
}

func (in Input) matches(id string, metadata *map[string]any) bool {
	if id != in.MessageID || metadata == nil || (*metadata)[InputKey] != in.ID.String() {
		return false
	}
	raw, err := json.Marshal((*metadata)[ActorKey])
	var actor gatewayapi.MessageActor
	return err == nil && json.Unmarshal(raw, &actor) == nil && actor.Type == in.Actor.Type && actor.Id == in.Actor.Id
}

func (in Input) resolve(ctx context.Context, client gatewayapi.ClientWithResponsesInterface) error {
	msg, err := client.SessionMessageGetWithResponse(ctx, in.Agent, in.Session, in.MessageID)
	if err != nil {
		return err
	}
	if msg.JSON200 != nil {
		info := msg.JSON200.Data
		kind, err := info.Discriminator()
		if err != nil {
			return err
		}
		if kind == "user" && !in.Synthetic {
			data, err := info.AsOpencodeSessionMessageUser()
			if err == nil && in.matches(data.Id, data.Metadata) {
				return nil
			}
		}
		if kind == "synthetic" && in.Synthetic {
			data, err := info.AsOpencodeSessionMessageSynthetic()
			if err == nil && in.matches(data.Id, data.Metadata) {
				return nil
			}
		}
		return ErrConflict
	}
	if msg.StatusCode() != http.StatusNotFound {
		return ErrUncertain
	}
	inbox, err := client.SessionInboxListWithResponse(ctx, in.Agent, in.Session)
	if err != nil {
		return err
	}
	if inbox.JSON200 != nil {
		for _, item := range inbox.JSON200.Data {
			kind, err := item.Discriminator()
			if err != nil {
				return err
			}
			if kind == "user" && !in.Synthetic {
				data, err := item.AsOpencodeSessionInboxUser()
				queued := err == nil && data.SessionID == in.Session
				if queued && in.matches(data.Id, data.Payload.Metadata) {
					return nil
				}
			}
			if kind == "synthetic" && in.Synthetic {
				data, err := item.AsOpencodeSessionInboxSynthetic()
				queued := err == nil && data.SessionID == in.Session
				if queued && in.matches(data.Id, data.Payload.Metadata) {
					return nil
				}
			}
		}
	}
	return ErrUncertain
}
