package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"mochiii/protocol"
)

// requestSniffers is every function that tells one request type from the rest.
var requestSniffers = map[string]func(json.RawMessage) bool{
	"edit": isApplyEditRequest, "undo": isUndoRequest, "status": isStatusRequest, "search": isSearchRequest,
	"approval": isToolApprovalResponse, "connect": isConnectRequest, "chats": isHistoryRequest, "mcp": isMCPRequest,
	"rules": isRulesRequest, "github": isGitHubRequest, "local": isLocalRequest, "instructions": isInstructionsRequest,
	"files": isFilesRequest, "dev_servers": isDevServersRequest,
}

// selects is the rule itself, read in full: what every sniffer must answer.
func selects(raw json.RawMessage, key string) bool {
	fields, ok := requestFields(raw)
	if !ok {
		return false
	}
	if key == "edit" {
		var edit protocol.EditBlockWire
		return hasObjectKey(fields, key, &edit)
	}
	return hasBoolKey(fields, key)
}

// THE SHORT WAY GIVES THE ANSWER OF THE LONG ONE, for every request type: plain,
// escaped, folded, doubled, two at once, nested, named inside a question.
//
// Neuter checks: drop escapesALetter from fieldsNaming; drop "dev_servers" from
// discriminatorKeys (the next test).
func TestARequestsKindIsTheSameReadTheShortWay(t *testing.T) {
	var bodies []string
	values := []string{"true", "false", "null", `{"path":"a"}`, "1", `"x"`}
	for key := range requestSniffers {
		for _, v := range values {
			bodies = append(bodies, fmt.Sprintf(`{%q:%s}`, key, v), fmt.Sprintf(`{ %q : %s , "prompt":"p"}`, key, v),
				fmt.Sprintf(`{%q:%s,%q:true}`, key, v, key), fmt.Sprintf(`{%q:%s}`, strings.ToUpper(key), v))
			for i := range key { // one letter, spelt as an escape in either case of hex
				bodies = append(bodies, fmt.Sprintf(`{"%s\u%04x%s":%s}`, key[:i], key[i], key[i+1:], v),
					fmt.Sprintf(`{"%s\u%04X%s":%s}`, key[:i], key[i], key[i+1:], v))
			}
		}
		for other := range requestSniffers {
			bodies = append(bodies, fmt.Sprintf(`{%q:true,%q:true}`, key, other))
		}
		question, _ := json.Marshal(map[string]string{"prompt": `what does {"` + key + `":true} do? <b> & "` + key + `"`})
		bodies = append(bodies, string(question), fmt.Sprintf(`{"a":{%q:true}}`, key), fmt.Sprintf(`[%q]`, key), fmt.Sprintf(`{%q:true`, key))
	}
	pieces := []string{`{`, `}`, `:`, `,`, `true`, `null`, `"`, `\`, `\u0075`, `ndo`, `"undo"`, `"files"`, `[`, `]`, ` `, `\\u0066`, `iles`}
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // the same bodies every run
	for range 20_000 {
		var b strings.Builder
		for range 1 + r.IntN(9) {
			b.WriteString(pieces[r.IntN(len(pieces))])
		}
		bodies = append(bodies, b.String())
	}
	chosen := map[string]int{}
	for _, body := range bodies {
		for key, is := range requestSniffers {
			got, want := is(json.RawMessage(body)), selects(json.RawMessage(body), key)
			if got != want {
				t.Fatalf("%s: is it %q? %v, want %v", body, key, got, want)
			}
			if got {
				chosen[key]++
			}
		}
	}
	for key := range requestSniffers {
		if chosen[key] < 5 { // the plain one, and escaped ones
			t.Errorf("only %d bodies were a %q request, so this shows little about it", chosen[key], key)
		}
	}
}

// EVERY REQUEST TYPE IS IN discriminatorKeys, or a body naming it and another is
// not refused as ambiguous. dev_servers was not, from the day it was added
// (#280): {"dev_servers":true,"undo":true} ran an undo.
func TestEveryRequestTypeIsADiscriminator(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), e.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok || len(c.Args) != 2 {
				return true
			}
			if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "fieldsNaming" {
				if lit, ok := c.Args[1].(*ast.BasicLit); ok {
					key, _ := strconv.Unquote(lit.Value)
					found[key] = true
				}
			}
			return true
		})
	}
	for key := range found {
		if !slices.Contains(discriminatorKeys[:], key) {
			t.Errorf("%q selects a request type and is not in discriminatorKeys", key)
		}
		if requestSniffers[key] == nil {
			t.Errorf("%q is not in this file's requestSniffers", key)
		}
	}
	if len(found) != len(discriminatorKeys) || len(found) != len(requestSniffers) {
		t.Errorf("%d request types in the source, %d in discriminatorKeys, %d here", len(found), len(discriminatorKeys), len(requestSniffers))
	}
}

// A LONG QUESTION IS NOT READ ONCE PER REQUEST TYPE. Reading it allocates its
// size; looking for a name allocates next to nothing.
//
// Neuter check: have fieldsNaming always call requestFields.
func TestALongQuestionIsNotReadToTellItsKind(t *testing.T) {
	body, err := json.Marshal(protocol.PromptRequest{ProtocolVersion: protocol.ProtocolVersion,
		Prompt: strings.Repeat(`if a < b && c { return "undo" }`+"\n", 20_000)})
	if err != nil {
		t.Fatal(err)
	}
	for key, is := range requestSniffers {
		if n := testing.AllocsPerRun(5, func() { is(body) }); n > 5 {
			t.Errorf("telling that a %d-byte question is no %q request made %.0f allocations: it was read", len(body), key, n)
		}
	}
}
