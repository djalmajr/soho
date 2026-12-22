package setuptext

import (
	"strings"
	"testing"
)

func TestSoh975RawObjectKeepsEveryMember(t *testing.T) {
	source := `{ "10" : 9007199254740993 , "2" : -0 , "hoo\u006bs" : "\u00E9 é \/ <&> \ud800" , "a" : 1 , "a" : [ 1.50 , 1e400 ] }`
	object, ok := ParseRawObject([]byte(source))
	if !ok {
		t.Fatal("not parsed")
	}
	got, ok := RenderRawDocument(object)
	want := `{
  "10": 9007199254740993,
  "2": -0,
  "hoo\u006bs": "\u00E9 é \/ <&> \ud800",
  "a": 1,
  "a": [
    1.50,
    1e400
  ]
}
`
	if !ok || got != want {
		t.Fatalf("ok=%v\n%s", ok, got)
	}
	if value, _ := object.Get("hooks"); string(value) != `"\u00E9 é \/ <&> \ud800"` {
		t.Fatalf("escaped key not found: %s", value)
	}
	if value, _ := object.Get("a"); string(value) != `[ 1.50 , 1e400 ]` {
		t.Fatalf("not the last of a repeated key: %s", value)
	}
}

func TestSoh975RawObjectEdits(t *testing.T) {
	object, ok := ParseRawObject([]byte(`{"a":1,"b":2,"a":3}`))
	if !ok {
		t.Fatal("not parsed")
	}
	object.Set("a", []byte("4"))
	object.Set("<new>", []byte("5"))
	if got := string(object.Encode()); got != `{"a":1,"b":2,"a":4,"<new>":5}` {
		t.Fatal(got)
	}
	object.Delete("a")
	if got := string(object.Encode()); got != `{"b":2,"<new>":5}` {
		t.Fatal(got)
	}
}

func TestSoh975RawObjectRefusesWhatIsNotAnObject(t *testing.T) {
	for _, source := range []string{"", " ", "null", "[]", "1", `"a"`, "{", `{"a":1,}`, "{}{}", "\ufeff{}"} {
		if _, ok := ParseRawObject([]byte(source)); ok {
			t.Errorf("%q parsed", source)
		}
	}
}

// The writers read what a user wrote: any shape is refused or merged, never a
// panic, and a merge of its own output changes nothing.
func TestSoh975SettingsWritersOnHostileInput(t *testing.T) {
	shapes := []string{"null", "false", "true", "0", `""`, "{}", "[]", "[null]", "[1]", "[{}]", `[{"hooks":null}]`, `[{"hooks":false}]`, `[{"hooks":{}}]`,
		`[{"hooks":[null,1,"x",[],{}]}]`, `[{"hooks":[{"command":null}]}]`, `[{"hooks":[{"command":false}]}]`, `[{"hooks":[{"command":{}}]}]`}
	var inputs []string
	for _, shape := range shapes {
		inputs = append(inputs, shape, `{"hooks":`+shape+`}`)
		for _, event := range []string{"UserPromptSubmit", "SessionStart", "Stop", "PostToolUse"} {
			inputs = append(inputs, `{"hooks":{"`+event+`":`+shape+`}}`)
		}
	}
	inputs = append(inputs, `{"hooks":{"Stop":`+strings.Repeat("[", 9000)+strings.Repeat("]", 9000)+`}}`)
	writers := []func(*string) *string{SettingsHooksResult, SettingsHooksGuardedResult, SettingsHookStopResult, SettingsHookStopGuardedResult, RemoveFeedbackHook}
	for _, input := range inputs {
		for i, write := range writers {
			content := input
			first := write(&content)
			if first == nil {
				continue
			}
			if second := write(first); second == nil || *second != *first {
				t.Fatalf("writer %d is not stable on %.200q", i, input)
			}
		}
	}
}

func TestSoh975RemoveFeedbackHookKeepsTheText(t *testing.T) {
	feedback := `{"hooks":[{"type":"command","command":"soho hook feedback"}]}`
	for _, test := range []struct{ name, seed, want string }{
		{
			name: "hooks goes with its last event",
			seed: `{"n":9007199254740993,"hooks":{"PostToolUse":[` + feedback + `]},"2":-0}`,
			want: "{\n  \"n\": 9007199254740993,\n  \"2\": -0\n}\n",
		},
		{
			name: "other events stay",
			seed: `{"hooks":{"10":1.50,"PostToolUse":[` + feedback + `,null]}}`,
			want: "{\n  \"hooks\": {\n    \"10\": 1.50,\n    \"PostToolUse\": [\n      null\n    ]\n  }\n}\n",
		},
		{
			// Nothing to remove: the text comes back as it was, layout and all.
			name: "nothing to remove",
			seed: `{ "n":1.50 ,"hooks":{"PostToolUse":[]}}`,
			want: `{ "n":1.50 ,"hooks":{"PostToolUse":[]}}`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := RemoveFeedbackHook(&test.seed)
			if got == nil || *got != test.want {
				t.Fatalf("got %v", got)
			}
		})
	}
}
