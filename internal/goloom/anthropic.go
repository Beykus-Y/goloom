package goloom

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

type anthropicBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}
type anthropicMessage struct {
	Role    string           `json:"role"`
	Content []anthropicBlock `json:"content"`
}
type anthropicTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}
type anthropicPayload struct {
	Model     string             `json:"model"`
	System    string             `json:"system,omitempty"`
	Messages  []anthropicMessage `json:"messages"`
	Tools     []anthropicTool    `json:"tools,omitempty"`
	MaxTokens int                `json:"max_tokens"`
	Stream    bool               `json:"stream"`
}

func validToolInput(raw []byte) bool {
	b := strings.TrimSpace(string(raw))
	return len(b) > 1 && len(b) <= 40<<10 && b[0] == '{' && json.Valid([]byte(b))
}

func anthropicRequest(model string, messages []completionMessage, specs []toolSpec) (anthropicPayload, error) {
	p := anthropicPayload{Model: model, MaxTokens: 4096, Stream: true}
	var system []string
	pending := map[string]bool{}
	add := func(role string, content []anthropicBlock) {
		if len(content) == 0 {
			return
		}
		if n := len(p.Messages); n > 0 && p.Messages[n-1].Role == role {
			p.Messages[n-1].Content = append(p.Messages[n-1].Content, content...)
		} else {
			p.Messages = append(p.Messages, anthropicMessage{role, content})
		}
	}
	invalid := errors.New("Could not encode provider conversation")
	for _, m := range messages {
		if len(pending) > 0 && m.Role != "tool" {
			return p, invalid
		}
		switch m.Role {
		case "system":
			if m.Content != "" {
				system = append(system, m.Content)
			}
		case "user":
			if m.Content != "" {
				add("user", []anthropicBlock{{Type: "text", Text: m.Content}})
			}
		case "assistant":
			// A bounded persisted history may start in the middle of a prior turn.
			if len(p.Messages) == 0 && len(m.Calls) == 0 {
				continue
			}
			var blocks []anthropicBlock
			if m.Content != "" {
				blocks = append(blocks, anthropicBlock{Type: "text", Text: m.Content})
			}
			for _, c := range m.Calls {
				if pending[c.ID] || c.ID == "" || c.Function.Name == "" || c.Type != "function" || !validToolInput([]byte(c.Function.Args)) {
					return p, invalid
				}
				pending[c.ID] = true
				blocks = append(blocks, anthropicBlock{Type: "tool_use", ID: c.ID, Name: c.Function.Name, Input: json.RawMessage(c.Function.Args)})
			}
			add("assistant", blocks)
		case "tool":
			if !pending[m.ToolCallID] {
				return p, invalid
			}
			delete(pending, m.ToolCallID)
			// Adjacent tool responses are grouped in one user turn immediately
			// following the assistant tool_use blocks, as required by Messages API.
			add("user", []anthropicBlock{{Type: "tool_result", ToolUseID: m.ToolCallID, Content: m.Content, IsError: strings.HasPrefix(m.Content, "Error:")}})
		default:
			return p, invalid
		}
	}
	if len(p.Messages) == 0 || p.Messages[0].Role != "user" || len(pending) > 0 {
		return p, invalid
	}
	p.System = strings.Join(system, "\n\n")
	for _, spec := range specs {
		p.Tools = append(p.Tools, anthropicTool{spec.Function.Name, spec.Function.Description, spec.Function.Parameters})
	}
	return p, nil
}

type anthropicEvent struct {
	Type         string         `json:"type"`
	Index        *int           `json:"index"`
	ContentBlock anthropicBlock `json:"content_block"`
	Delta        struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
}
type incomingBlock struct {
	kind, id, name string
	input          json.RawMessage
	parts          strings.Builder
	closed         bool
}

func readAnthropic(body io.Reader, emit func(string) error) (completionMessage, error) {
	m := completionMessage{Role: "assistant"}
	var text strings.Builder
	invalid := errors.New("Provider returned an invalid Anthropic stream")
	limited := &io.LimitedReader{R: body, N: (4 << 20) + 1}
	sc := bufio.NewScanner(limited)
	sc.Buffer(make([]byte, 8192), 256<<10)
	blocks := make([]*incomingBlock, 0, 8)
	begun, terminal := false, false
	stop := ""
	var name string
	var data strings.Builder
	var events int
	sendText := func(s string) error {
		if len(s)+text.Len() > 64<<10 {
			return errors.New("Response too long")
		}
		if s == "" {
			return nil
		}
		text.WriteString(s)
		if e := emit(s); e != nil {
			return errors.New("Client disconnected")
		}
		return nil
	}
	process := func() error {
		if data.Len() == 0 {
			return nil
		}
		events++
		if events > 10000 {
			return invalid
		}
		var ev anthropicEvent
		if e := json.Unmarshal([]byte(data.String()), &ev); e != nil || ev.Type == "" || name != "" && name != ev.Type {
			return invalid
		}
		if ev.Type == "ping" {
			return nil
		}
		if ev.Type == "error" {
			return errors.New("Anthropic provider reported an error")
		}
		index := func() int {
			if ev.Index == nil {
				return -1
			}
			return *ev.Index
		}()
		switch ev.Type {
		case "message_start":
			if begun {
				return invalid
			}
			begun = true
		case "content_block_start":
			if !begun || stop != "" || index != len(blocks) || index >= 64 || len(blocks) > 0 && !blocks[len(blocks)-1].closed {
				return invalid
			}
			b := ev.ContentBlock
			block := &incomingBlock{kind: b.Type, id: b.ID, name: b.Name, input: b.Input}
			blocks = append(blocks, block)
			switch b.Type {
			case "text":
				return sendText(b.Text)
			case "tool_use":
				if len(b.ID) == 0 || len(b.ID) > 128 || len(b.Name) == 0 || len(b.Name) > 48 {
					return invalid
				}
			default:
				// Unknown or provider-side blocks and reasoning are intentionally
				// not replayed or exposed by the bounded client tool loop.
			}
		case "content_block_delta":
			if !begun || stop != "" || index < 0 || index >= len(blocks) || blocks[index].closed {
				return invalid
			}
			b := blocks[index]
			switch ev.Delta.Type {
			case "text_delta":
				if b.kind != "text" {
					return invalid
				}
				return sendText(ev.Delta.Text)
			case "input_json_delta":
				if b.kind != "tool_use" || b.parts.Len()+len(ev.Delta.PartialJSON) > 40<<10 {
					return invalid
				}
				b.parts.WriteString(ev.Delta.PartialJSON)
			}
		case "content_block_stop":
			if !begun || stop != "" || index < 0 || index >= len(blocks) || blocks[index].closed {
				return invalid
			}
			blocks[index].closed = true
		case "message_delta":
			if !begun || len(blocks) > 0 && !blocks[len(blocks)-1].closed {
				return invalid
			}
			if ev.Delta.StopReason != "" {
				if stop != "" {
					return invalid
				}
				stop = ev.Delta.StopReason
			}
		case "message_stop":
			if !begun || stop == "" || len(blocks) > 0 && !blocks[len(blocks)-1].closed {
				return invalid
			}
			terminal = true
		}
		return nil
	}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if e := process(); e != nil {
				return m, e
			}
			name = ""
			data.Reset()
			if terminal {
				break
			}
		case strings.HasPrefix(line, "event:"):
			name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			value := strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " ")
			if data.Len()+len(value) > 256<<10 {
				return m, invalid
			}
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(value)
		}
		if terminal {
			break
		}
	}
	if !terminal && data.Len() > 0 {
		if e := process(); e != nil {
			return m, e
		}
	}
	if !terminal || sc.Err() != nil || limited.N <= 0 {
		return m, errors.New("Provider stream was interrupted")
	}
	seen := map[string]bool{}
	for _, b := range blocks {
		if b.kind != "tool_use" {
			continue
		}
		args := b.parts.String()
		if args == "" {
			args = string(b.input)
		}
		if !validToolInput([]byte(args)) || seen[b.id] || len(m.Calls) >= 8 {
			return m, invalid
		}
		seen[b.id] = true
		c := toolCall{ID: b.id, Type: "function"}
		c.Function.Name = b.name
		c.Function.Args = args
		m.Calls = append(m.Calls, c)
	}
	if stop == "max_tokens" || stop == "refusal" || stop == "model_context_window_exceeded" {
		return m, errors.New("Provider did not complete the response")
	}
	if stop == "tool_use" && len(m.Calls) == 0 || stop != "tool_use" && len(m.Calls) != 0 {
		return m, invalid
	}
	if stop != "tool_use" && stop != "end_turn" && stop != "stop_sequence" {
		return m, errors.New("Unsupported Anthropic stop reason")
	}
	m.Content = text.String()
	return m, nil
}
