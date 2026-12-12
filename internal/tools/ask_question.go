package tools

import (
	"context"
	"encoding/json"
	"errors"
)

// askQuestion waits for user input without a deadline.
var askQuestion = Tool{Type: "function", Name: "ask_question",
	Description: "Ask user a question for clarifying or gathering information needed to complete the task. For example, ask the user clarifying questions about a key implementation decision. You should only ask one question. Provide an array of 2-5 options for the user to choose from. Never include an option to toggle to Act mode. The run continues after the user answers: keep working on the task using their answer.",
	Parameters:  json.RawMessage(`{"type":"object","properties":{"question":{"type":"string","minLength":1,"description":"The single question to ask the user. E.g. \"How can I help you?\""},"options":{"type":"array","items":{"type":"string","minLength":1},"minItems":2,"maxItems":5,"description":"Array of 2-5 user-selectable answer options for the single question"}},"required":["question","options"],"additionalProperties":false}`), Run: runQuestion}

// Question is the model's original text and ordered list of choices.
type Question struct {
	Question string   `json:"question"`
	Options  []string `json:"options"`
}

// questionHandlerKey isolates the question callback from other values carried by the tool context.
type questionHandlerKey struct{}

// questionHandler lets a tool batch wait for a response supplied by its interactive host.
type questionHandler func(context.Context, Question) Result

// WithQuestionHandler binds interactive input to a single tool batch.
func WithQuestionHandler(ctx context.Context, fn func(context.Context, Question) Result) context.Context {
	return context.WithValue(ctx, questionHandlerKey{}, questionHandler(fn))
}

// runQuestion validates the offered choices, delegates to the interactive host, and rejects an empty response.
func runQuestion(ctx context.Context, _ string, args json.RawMessage) (Result, error) {
	var q Question
	if err := json.Unmarshal(args, &q); err != nil {
		return Result{}, err
	}
	if q.Question == "" || len(q.Options) < 2 || len(q.Options) > 5 {
		return Result{}, errors.New("ask_question requires a question and 2-5 options")
	}
	for _, option := range q.Options {
		if option == "" {
			return Result{}, errors.New("answer options must be non-empty strings")
		}
	}
	var answer Result
	if ask, ok := ctx.Value(questionHandlerKey{}).(questionHandler); ok && ctx.Err() == nil {
		answer = ask(ctx, q)
	}
	if jsTrim(answer.Text) == "" && len(answer.Images) == 0 {
		return Result{}, errors.New("The user did not answer. Do not assume an answer: make a reasonable choice and say so, or stop and report what you need.")
	}
	return answer, nil
}
