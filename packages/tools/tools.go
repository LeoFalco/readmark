// Package tools has what the MCP servers of this repository share about their WhatsApp tools: the
// names, descriptions and arguments the model reads, the shapes of the answers, and how a Go value
// becomes a tool result. A server brings where the messages are stored and how WhatsApp is reached.
package tools

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Spec is what the model reads about a tool that takes In. The Args section of the description
// describes the arguments; each server tests it against the input schema.
type Spec[In any] struct {
	Name        string
	Description string
	Fixes       []SchemaFix
}

func (sp Spec[In]) Tool() *mcp.Tool {
	schema, err := jsonschema.For[In](nil)
	if err != nil {
		panic(err)
	}
	for _, fix := range sp.Fixes {
		fix(schema)
	}
	return &mcp.Tool{Name: sp.Name, Description: sp.Description, InputSchema: schema}
}

type SchemaFix func(*jsonschema.Schema)

// Defaults sets the values the SDK fills in for omitted arguments before decoding them.
func Defaults(values map[string]any) SchemaFix {
	return func(s *jsonschema.Schema) {
		for name, v := range values {
			raw, _ := json.Marshal(v)
			s.Properties[name].Default = raw
		}
	}
}

func Enum(name string, values ...string) SchemaFix {
	return func(s *jsonschema.Schema) {
		for _, v := range values {
			s.Properties[name].Enum = append(s.Properties[name].Enum, v)
		}
	}
}

func IndentJSON(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return fmt.Sprint(v)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// CallResult shapes a value as the Python server (FastMCP) these tools come from did: the value
// under structuredContent.result, and as text one block per list item, the string as is, or the
// object as indented JSON; nothing for nil.
func CallResult(name string, value any, err error) *mcp.CallToolResult {
	if err != nil {
		return &mcp.CallToolResult{IsError: true,
			Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("Error executing tool %s: %v", name, err)}}}
	}
	res := &mcp.CallToolResult{Content: []mcp.Content{}, StructuredContent: map[string]any{"result": value}}
	if _, ok := value.(MessageContext); ok {
		// A result with its own fields was sent as the object itself, not wrapped in "result".
		res.StructuredContent = value
	}
	text := func(s string) { res.Content = append(res.Content, &mcp.TextContent{Text: s}) }
	v := reflect.ValueOf(value)
	switch {
	case value == nil, v.Kind() == reflect.Pointer && v.IsNil():
	case v.Kind() == reflect.Pointer && v.Elem().Kind() == reflect.String:
		text(v.Elem().String())
	case v.Kind() == reflect.String:
		text(v.String())
	case v.Kind() == reflect.Slice:
		for i := range v.Len() {
			text(IndentJSON(v.Index(i).Interface()))
		}
	default:
		text(IndentJSON(value))
	}
	return res
}
