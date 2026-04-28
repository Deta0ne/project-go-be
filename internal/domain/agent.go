package domain

import (
	"context"
	"encoding/json"
)

const (
	AgentHandle    = "Samaritan"
	AgentUserID    = "01J000000000000000SAMARIT"
	AgentUserEmail = "samaritan@agent.local"
	AgentUsername  = "samaritan"
)

// AgentToolSpec defines a single callable tool the LLM can invoke.
// JSONSchema must be a valid JSON schema object for the tool arguments.
type AgentToolSpec struct {
	Name        string
	Description string
	JSONSchema  map[string]any
}

// AgentToolCall is one model-requested function invocation.
type AgentToolCall struct {
	ID        string
	Name      string
	Arguments json.RawMessage
}

// AgentTurn is one model step containing optional tool calls and/or final text.
type AgentTurn struct {
	AssistantText string
	ToolCalls     []AgentToolCall
}

// AgentGenerator is a provider-agnostic interface for tool-calling turns.
type AgentGenerator interface {
	NextTurn(ctx context.Context, req AgentGenerateRequest) (*AgentTurn, error)
}

// AgentMessage is a compact chat transcript message used by the agent prompt.
type AgentMessage struct {
	Role    string
	Content string
}

// AgentToolResult is the result of a tool invocation sent back to the model.
type AgentToolResult struct {
	ToolCallID string
	Name       string
	Arguments  json.RawMessage
	ResultJSON json.RawMessage
	IsError    bool
}

// AgentGenerateRequest carries the model context for one step.
type AgentGenerateRequest struct {
	SystemPrompt string
	Messages     []AgentMessage
	Tools        []AgentToolSpec
	ToolResults  []AgentToolResult
}

// AgentNotifier is called by chat service when a mention is detected.
type AgentNotifier interface {
	OnMention(ctx context.Context, callerID, callerEmail, projectID string, trigger MessageView)
}

// AgentServicer is the business contract for mention-triggered chat automation.
type AgentServicer interface {
	AgentNotifier
}
