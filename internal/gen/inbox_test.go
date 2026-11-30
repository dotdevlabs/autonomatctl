package gen

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// The inbox part "context" collides with ctlkit's global --context, so the
// body field is exposed as --attr-context and still sent as "context".
func TestReservedBodyFieldGetsAttrFlag(t *testing.T) {
	sp := pinnedSpec(t)
	srv := newStub(t)
	byOp := commandsByOperation(testRoot(t, sp, srv.URL, fastCfg()))
	c := byOp["updateInboxItem"]
	if f := c.Flags().Lookup("attr-context"); f == nil || !strings.Contains(f.Usage, "context") {
		t.Fatal("update has no --attr-context flag with a mapping note")
	}
	if c.Flags().Lookup("context") != nil {
		t.Error("local --context shadows the global flag")
	}
	args := []string{"inbox-items", "update", "i1", "--attr-context", "why now"}
	if _, stderr, err := run(t, sp, srv.URL, args...); err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	reqs := srv.requests()
	var doc struct {
		Data struct {
			Attributes map[string]any `json:"attributes"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(reqs[len(reqs)-1].Body), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Data.Attributes["context"] != "why now" || len(doc.Data.Attributes) != 1 {
		t.Errorf("attributes = %v", doc.Data.Attributes)
	}
}

func TestInboxOptionsTakeJSONArray(t *testing.T) {
	sp := pinnedSpec(t)
	srv := newStub(t)
	for _, opts := range []string{
		`[{"key":"a","label":"A","consequence":"Continue","call":{"capability":"deploy","arguments":{"subcommand":"deploy","settings":{"regions":["us","eu"],"enabled":true}},"reason":"Ship approved revision"},"value_request":{"kind":"input","label":"Release name","type":"text","required":true}},{"key":"b","label":"Wait","consequence":"Defer"}]`,
		`[{"key":"a","label":"A","consequence":"Continue"}]`,
	} {
		if _, stderr, err := run(t, sp, srv.URL, "inbox-items", "update", "i1", "--options", opts); err != nil {
			t.Fatalf("%v\n%s", err, stderr)
		}
		reqs := srv.requests()
		data := decode(t, reqs[len(reqs)-1].Body)["data"].(map[string]any)
		attrs := data["attributes"].(map[string]any)
		var want any
		if err := json.Unmarshal([]byte(opts), &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(attrs["options"], want) {
			t.Errorf("options = %v, want %v", attrs["options"], want)
		}
	}
	n := len(srv.requests())
	_, _, err := run(t, sp, srv.URL, "inbox-items", "update", "i1", "--options", `{"key":"a"}`)
	if err == nil || !strings.Contains(err.Error(), "--options") {
		t.Errorf("non-array options: %v", err)
	}
	if len(srv.requests()) != n {
		t.Error("a request was sent for invalid options")
	}
}

func TestInboxEscalationCreate(t *testing.T) {
	sp := pinnedSpec(t)
	srv := newStub(t)
	base := []string{"inbox-items", "create"}
	for _, invalid := range [][]string{{"--category", "decision"}, {"--automation_assessment", "{}"}} {
		if _, _, err := run(t, sp, srv.URL, append(base, invalid...)...); err == nil {
			t.Fatalf("accepted incomplete or obsolete arguments %v", invalid)
		}
	}
	if len(srv.requests()) != 0 {
		t.Fatal("sent a request with incomplete or obsolete arguments")
	}
	options := `[{"key":"go","label":"Proceed","consequence":{"continues":"Pilot","spent":"$10","not_done":"Full rollout"}},{"key":"wait","label":"Wait","consequence":{"continues":"Review","spent":"$0","not_done":"Pilot"}}]`
	plan := `{"action":"grant","target":"Capability:7","exact_change":{"scope":{"project":"pilot"},"expires_at":"2030-01-01T00:00:00Z","uses":1},"summary":"Allow future pilot runs"}`
	args := append(base, "--subject", "Approve the pilot?", "--category", "decision",
		"--escalation_chain", `[{"agent_id":5,"reason":"Approval is required"}]`,
		"--request", `{"action":"enable","target":"pilot","exact_change":"enable one project","duration":"one day","values":{"enabled":true}}`,
		"--evidence", "Pilot checks passed", "--options", options, "--recommendation", "go",
		"--prepared_result", "Pilot configuration is ready", "--unblocks", "Limited rollout",
		"--money_at_stake", `{"amount_minor":1000,"currency":"USD"}`)
	for _, tc := range []struct {
		name  string
		extra []string
		want  map[string]any
	}{
		{"permission", []string{"--request_type", "permission", "--automation_plan", plan},
			map[string]any{"request_type": "permission", "automation_plan": decode(t, []byte(plan))}},
		{"question", []string{"--request_type", "question", "--work_item_id", "42"},
			map[string]any{"request_type": "question"}},
		{"default question", []string{"--work_item_id", "42"},
			map[string]any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(srv.requests())
			if _, _, err := run(t, sp, srv.URL, append(args, tc.extra...)...); err != nil {
				t.Fatal(err)
			}
			reqs := srv.requests()
			if len(reqs) != before+1 {
				t.Fatalf("sent %d requests, want 1", len(reqs)-before)
			}
			req := reqs[before]
			if req.Method != "POST" || req.Path != "/inbox_items" || req.ContentType != "application/vnd.api+json" {
				t.Errorf("unexpected request %s %s (%s)", req.Method, req.Path, req.ContentType)
			}
			got := decode(t, req.Body)["data"].(map[string]any)
			attrs := got["attributes"].(map[string]any)
			if got["type"] != "inbox-items" || len(attrs) != 10+len(tc.want) ||
				!reflect.DeepEqual(attrs["options"], decode(t, []byte(`{"options":`+options+`}`))["options"]) {
				t.Errorf("unexpected create document %v", got)
			}
			for _, name := range []string{"request_type", "automation_plan"} {
				want, wantPresent := tc.want[name]
				value, present := attrs[name]
				if present != wantPresent || !reflect.DeepEqual(value, want) {
					t.Errorf("%s = %v (present %t), want %v (present %t)", name, value, present, want, wantPresent)
				}
			}
			// The work item is a JSON:API relationship with a string id, not an attribute.
			if _, ok := attrs["work_item_id"]; ok {
				t.Error("work_item_id must not be sent as an attribute")
			}
			wantRels := map[string]any{"work_item": map[string]any{"data": map[string]any{"type": "work-items", "id": "42"}}}
			if tc.name == "permission" {
				wantRels = nil
			}
			if gotRels, _ := got["relationships"].(map[string]any); !reflect.DeepEqual(gotRels, wantRels) {
				t.Errorf("relationships = %v, want %v", gotRels, wantRels)
			}
		})
	}
}

func TestWorkItemVerificationCheck(t *testing.T) {
	sp := pinnedSpec(t)
	const check = `{"path":"checks[0].status","expected":"ready"}`
	for _, tc := range []struct {
		name  string
		flag  string
		value string
		want  map[string]any
	}{
		{"save", "--verification_check", check, map[string]any{"verification_check": decode(t, []byte(check))}},
		{"clear", "--verification_check", "null", map[string]any{"verification_check": nil}},
		{"omit", "--title", "Updated title", map[string]any{"title": "Updated title"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newStub(t)
			if _, _, err := run(t, sp, srv.URL, "work-items", "update", "42", tc.flag, tc.value, "--json"); err != nil {
				t.Fatal(err)
			}
			reqs := srv.requests()
			if len(reqs) != 1 || reqs[0].Method != "PATCH" || reqs[0].Path != "/work_items/42" {
				t.Fatalf("unexpected requests: %v", reqs)
			}
			data := decode(t, reqs[0].Body)["data"].(map[string]any)
			if !reflect.DeepEqual(data["attributes"], tc.want) {
				t.Errorf("attributes = %v, want %v", data["attributes"], tc.want)
			}
		})
	}
}

func TestWorkItemCreateRequiresWorkable(t *testing.T) {
	sp := pinnedSpec(t)
	byOp := commandsByOperation(testRoot(t, sp, "http://unused.invalid", fastCfg()))
	c := byOp["createWorkItem"]
	for _, n := range []string{"workable_type", "workable_id", "product_id"} {
		f := c.Flags().Lookup(n)
		if f == nil || len(f.Annotations[cobra.BashCompOneRequiredFlag]) != 1 {
			t.Errorf("--%s is not required", n)
		}
	}
}

func TestRelationshipFlags(t *testing.T) {
	sp := pinnedSpec(t)
	rel := func(typ, id string) map[string]any {
		return map[string]any{"data": map[string]any{"type": typ, "id": id}}
	}
	for _, tc := range []struct {
		name string
		args []string
		want map[string]any
	}{
		{"set to-one", []string{"work-items", "update", "42", "--responsible_agent_id", "7"},
			map[string]any{"responsible_agent": rel("agent-roles", "7")}},
		{"clear nullable to-one", []string{"work-items", "update", "42", "--responsible_agent_id", ""},
			map[string]any{"responsible_agent": map[string]any{"data": nil}}},
		{"to-many", []string{"work-items", "update", "42", "--depends_on_ids", "3", "--depends_on_ids", "4"},
			map[string]any{"depends_on": map[string]any{"data": []any{
				map[string]any{"type": "work-items", "id": "3"}, map[string]any{"type": "work-items", "id": "4"}}}}},
		{"typed to-one", []string{"schedules", "update", "9", "--subject_id", "5", "--subject_type", "initiatives"},
			map[string]any{"subject": rel("initiatives", "5")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newStub(t)
			if _, _, err := run(t, sp, srv.URL, tc.args...); err != nil {
				t.Fatal(err)
			}
			reqs := srv.requests()
			data := decode(t, reqs[len(reqs)-1].Body)["data"].(map[string]any)
			if !reflect.DeepEqual(data["relationships"], tc.want) {
				t.Errorf("relationships = %v, want %v", data["relationships"], tc.want)
			}
			if _, ok := data["attributes"]; ok && len(data["attributes"].(map[string]any)) > 0 {
				t.Errorf("relationship flags leaked into attributes: %v", data["attributes"])
			}
		})
	}
	for _, tc := range []struct {
		name string
		args []string
		msg  string
	}{
		{"type without id", []string{"schedules", "update", "9", "--subject_type", "initiatives"}, "--subject_type needs --subject_id"},
		{"id without type", []string{"schedules", "update", "9", "--subject_id", "5"}, "--subject_id needs --subject_type"},
		{"clear required", []string{"work-items", "create", "--item_type", "report", "--title", "T", "--current_state_evidence", "e", "--desired_outcome", "d", "--description", "x", "--product_id", "", "--workable_id", "1", "--workable_type", "initiatives", "--responsible_agent_id", "1"}, "cannot be cleared"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newStub(t)
			_, _, err := run(t, sp, srv.URL, tc.args...)
			if err == nil || !strings.Contains(err.Error(), tc.msg) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.msg)
			}
			if len(srv.requests()) != 0 {
				t.Error("an invalid relationship reached the API")
			}
		})
	}
}
