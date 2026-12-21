package bifrost

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// maxStream bounds the bytes of one streamed answer, as the whole-body read bounds a JSON one.
const maxStream = 16 << 20

// errBrokenStream means the stream ended before the model finished: the connection closed or the
// gateway sent an error part.
var errBrokenStream = errors.New("stream broken")

// streamChunk is one data line of a streamed chat completion.
type streamChunk struct {
	Model   string `json:"model"`
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			Reasoning        string `json:"reasoning"`
			ReasoningContent string `json:"reasoning_content"`
			ToolCalls        []struct {
				Index    *int   `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage       *chatUsage `json:"usage"`
	ExtraFields struct {
		Provider string `json:"provider"`
	} `json:"extra_fields"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// readStream assembles a streamed chat completion into the response a whole-body call returns. onData
// runs on every data line: the caller resets its idle timer there; comment lines (pings) do not count.
// On an error it returns what arrived so far and whether any data line did.
func readStream(r io.Reader, onData func()) (chatResponse, bool, error) {
	var (
		cr        chatResponse
		msg       chatMsg
		finish    string
		reasoning strings.Builder
		content   strings.Builder
		calls     []toolCall
		byIndex   = map[int]int{}
		started   bool
		read      int
	)
	done := func() chatResponse {
		msg.Content = content.String()
		msg.Reasoning = reasoning.String()
		msg.ToolCalls = calls
		cr.Choices = []chatChoice{{Message: msg, FinishReason: finish}}
		return cr
	}
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadString('\n')
		read += len(line)
		if read > maxStream {
			return done(), started, fmt.Errorf("bifrost: stream over %d MiB", maxStream>>20)
		}
		if s := strings.TrimSpace(line); strings.HasPrefix(s, "data:") {
			data := strings.TrimSpace(strings.TrimPrefix(s, "data:"))
			if data == "[DONE]" {
				return done(), started, nil
			}
			started = true
			if onData != nil {
				onData()
			}
			var ch streamChunk
			if jerr := json.Unmarshal([]byte(data), &ch); jerr != nil {
				return done(), started, fmt.Errorf("bifrost: undecodable stream part: %.200s: %w", data, errBrokenStream)
			}
			if ch.Error != nil {
				return done(), started, fmt.Errorf("bifrost: %s: %w", ch.Error.Message, errBrokenStream)
			}
			if ch.Model != "" {
				cr.Model = ch.Model
			}
			if ch.ExtraFields.Provider != "" {
				cr.ExtraFields.Provider = ch.ExtraFields.Provider
			}
			if ch.Usage != nil {
				cr.Usage = *ch.Usage
				cr.hasUsage = true
			}
			for _, c := range ch.Choices {
				content.WriteString(c.Delta.Content)
				// Some gateways send the same piece under both names: take one, as a whole answer does.
				reasoning.WriteString(cmp.Or(c.Delta.Reasoning, c.Delta.ReasoningContent))
				if c.FinishReason != nil && *c.FinishReason != "" {
					finish = *c.FinishReason
				}
				for _, d := range c.Delta.ToolCalls {
					i := -1
					if d.Index != nil {
						if j, ok := byIndex[*d.Index]; ok {
							i = j
						}
					} else if d.ID == "" && len(calls) > 0 {
						i = len(calls) - 1 // a part without index or id continues the last call
					}
					if i < 0 {
						calls = append(calls, toolCall{})
						i = len(calls) - 1
						if d.Index != nil {
							byIndex[*d.Index] = i
						}
					}
					tc := &calls[i]
					if tc.ID == "" {
						tc.ID = d.ID
					}
					if tc.Type == "" {
						tc.Type = d.Type
					}
					if tc.Function.Name == "" {
						tc.Function.Name = d.Function.Name
					}
					tc.Function.Arguments += d.Function.Arguments
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) && finish != "" {
				return done(), started, nil // some servers end without [DONE]
			}
			if errors.Is(err, io.EOF) {
				return done(), started, fmt.Errorf("bifrost: stream ended before the answer finished: %w", errBrokenStream)
			}
			return done(), started, fmt.Errorf("bifrost: read stream: %w", err)
		}
	}
}
