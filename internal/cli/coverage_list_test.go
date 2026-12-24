package cli

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
)

type coverageItem struct {
	ID       string   `json:"id"`
	Outcomes []string `json:"outcomes"`
}

// generalCodes are the codes that every command has: success and usage. A
// command whose own codes no document gives has only these, and a run warns
// about each other code that it returns.
var generalCodes = []string{"0", "2"}

// documentedCodes has the codes that a document of this repository gives for
// one command. 0 and 2 (usage) are of every command, and the general 3 (unknown
// agent or role) and 4 (state or Herdr failure) of each one that takes an agent
// or a role. The name after each entry says where the others are.
var documentedCodes = map[string][]string{
	"accept":          {"0", "2", "3", "4", "9", "16"},                                          // help
	"clean":           {"0", "2", "4"},                                                          // feature-map.md
	"collaborate":     {"0", "2", "15"},                                                         // commands.md
	"collect":         {"0", "2", "3", "4", "6", "16"},                                          // help, commands.md, feature-map.md
	"compact":         {"0", "2", "3", "4", "9"},                                                // help, commands.md
	"config":          {"0", "2"},                                                               // commands.md
	"copies":          {"0", "2", "3", "4"},                                                     // help, commands.md
	"dispatch":        {"0", "2", "3", "4", "6", "7", "9", "10", "11", "14", "15", "16"},        // help, SKILL.md
	"evidence":        {"0", "1", "2"},                                                          // help
	"feedback":        {"0", "2"},                                                               // commands.md
	"find":            {"0", "1", "2", "4"},                                                     // commands.md
	"friction":        {"0", "2"},                                                               // commands.md
	"gate":            {"0", "2", "124", "125"},                                                 // help; else the code of its program
	"handoff":         {"0", "2", "3", "4", "6"},                                                // feature-map.md
	"hook":            {"0", "2", "18"},                                                         // help
	"init":            {"0", "2", "4"},                                                          // SKILL.md, feature-map.md
	"install":         {"0", "2"},                                                               // help
	"inventory":       {"0", "2", "4"},                                                          // commands.md
	"job":             {"0", "2", "3", "4", "7", "9", "11", "14", "19", "20", "21", "22", "24"}, // docs/job-contract.md
	"lint":            {"0", "2", "3"},                                                          // help, SKILL.md
	"metrics":         {"0", "2", "4"},                                                          // commands.md
	"model-set":       {"0", "1", "2", "3", "4", "10"},                                          // help
	"models":          {"0", "1", "2"},                                                          // SKILL.md, kinds.md
	"mutation-copy":   {"0", "1", "2", "4", "6"},                                                // commands.md, mutation-copies.md
	"mutation-guard":  {"0", "1", "2"},                                                          // SKILL.md
	"pressure":        {"0", "2"},                                                               // feature-map.md
	"procs":           {"0", "2", "3", "4"},                                                     // help, commands.md
	"promote":         {"2"},                                                                    // help: retired, only its help exits 0
	"queue":           {"0", "2", "124", "125", "129", "130", "143"},                            // help; else the code of its program
	"release":         {"0", "2", "3", "4", "10"},                                               // SKILL.md, commands.md
	"release-status":  {"0", "1", "2"},                                                          // help
	"reopen":          {"0", "2", "3", "4", "8", "10", "25"},                                    // SKILL.md, commands.md
	"report":          {"0", "1", "2"},                                                          // feature-map.md
	"review-context":  {"0", "2"},                                                               // SKILL.md
	"review-snapshot": {"0", "2"},                                                               // help
	// help: it runs spawn and then dispatch, so it has the codes of both.
	"run":      {"0", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12", "13", "14", "15", "16", "25"},
	"roster":   {"0", "2", "4"},                                                                        // feature-map.md
	"send":     {"0", "2", "3", "4", "15", "17", "18"},                                                 // help, commands.md
	"session":  {"0", "2"},                                                                             // SKILL.md
	"setup":    {"0", "2"},                                                                             // SKILL.md
	"spawn":    {"0", "2", "3", "4", "5", "7", "8", "10", "12", "13", "14", "25"},                      // SKILL.md, commands.md
	"stats":    {"0", "2"},                                                                             // commands.md
	"status":   {"0", "2", "3", "4", "9", "11", "14", "15"},                                            // SKILL.md, commands.md, troubleshooting.md
	"title":    {"0", "2", "4"},                                                                        // feature-map.md
	"tmp":      {"0", "2"},                                                                             // help
	"update":   {"0", "1", "2"},                                                                        // help
	"validate": {"0", "1", "2", "5"},                                                                   // help, commands.md
	"wait":     {"0", "2", "3", "4", "6", "7", "9", "10", "11", "14", "15", "16", "129", "130", "143"}, // SKILL.md
	"worktree": {"0", "2", "4"},                                                                        // help, feature-map.md
}

// coverageItems is what coverage.config.json lists as the surface "command".
func coverageItems(commands map[string]bool) []coverageItem {
	items := []coverageItem{
		{coverageHelp, []string{"0", "2"}}, {coverageVersion, []string{"0"}},
		{coveragePlugin, generalCodes}, {coverageUnknown, []string{"2"}},
	}
	for command := range commands {
		codes, documented := documentedCodes[command]
		if !documented {
			codes = generalCodes
		}
		items = append(items, coverageItem{command, codes})
	}
	slices.SortFunc(items, func(a, b coverageItem) int {
		if a.ID < b.ID {
			return -1
		}
		return 1
	})
	return items
}

// TestCoverageList prints the list for tools/coverage and checks it against
// the commands the program knows.
func TestCoverageList(t *testing.T) {
	items := coverageItems(productCommands)
	listed := map[string]bool{}
	for _, item := range items {
		if listed[item.ID] {
			t.Errorf("%s is listed twice", item.ID)
		}
		if len(item.Outcomes) == 0 {
			t.Errorf("%s has no exit code", item.ID)
		}
		listed[item.ID] = true
	}
	for command := range knownCommands {
		if command != "not-ported" && !listed[command] { // cli_test.go adds not-ported.
			t.Errorf("%s is in knownCommands and not in the list", command)
		}
	}
	for command := range documentedCodes {
		if !knownCommands[command] {
			t.Errorf("documentedCodes has %s, which is not a command", command)
		}
	}
	if extra := len(items) - 4; extra != len(knownCommands)-1 {
		t.Errorf("the list has %d commands, and knownCommands has %d", extra, len(knownCommands)-1)
	}
	if listed["not-ported"] {
		t.Error("the list has a name that only the tests register")
	}
	data, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("coverage-list: %s\n", data)
}

// A command added to the program is listed without another edit.
func TestCoverageListTakesANewCommand(t *testing.T) {
	for _, item := range coverageItems(map[string]bool{"brand-new": true}) {
		if item.ID == "brand-new" {
			if !slices.Equal(item.Outcomes, generalCodes) {
				t.Fatalf("its codes are %v", item.Outcomes)
			}
			return
		}
	}
	t.Fatal("the new command is not in the list")
}
