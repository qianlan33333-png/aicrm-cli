package crmcli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	catalog "github.com/qianlan33333-png/aicrm-cli/internal/clicatalog/port"
)

func runAgent(t *testing.T, want int, stdin string, args ...string) string {
	t.Helper()
	var out, stderr bytes.Buffer
	if got := Run(args, strings.NewReader(stdin), &out, &stderr); got != want {
		t.Fatalf("exit=%d want=%d: %s %s", got, want, out.String(), stderr.String())
	}
	return out.String()
}
func TestAgentDiscovery(t *testing.T) {
	for id, g := range agentGuides {
		op, ok := catalog.Find(id)
		if !ok || op.Binding == nil {
			t.Fatal(id)
		}
		for _, next := range g.Next {
			target, ok := catalog.Find(next.Operation)
			if !ok || target.Binding == nil || target.Binding.Method != "GET" || target.Binding.Auth != op.Binding.Auth {
				t.Fatal(id, next)
			}
			targetFields := agentDescription(target)["inputs"].(map[string]any)
			for input := range next.Inputs {
				if targetFields[input] == nil {
					t.Fatal("invalid destination", id, next.Operation, input)
				}
			}
		}
		fields := agentDescription(op)["inputs"].(map[string]any)
		for field := range g.Source {
			if !strings.HasPrefix(field, "body.") && fields[field] == nil {
				t.Fatal("invalid source", id, field)
			}
		}
		b := runAgent(t, 0, "", "docs", "operation", id, "--view", "agent")
		if !strings.Contains(b, g.Purpose) || strings.Contains(b, "definitions") {
			t.Fatal(b)
		}
	}
	for term, want := range map[string]string{"refund": refundsOp, "customer 360": customerOp, "execution receipts": receiptsOp, tagSubmitOp: tagSubmitOp} {
		var got struct{ Matches []struct{ Operation string } }
		raw := runAgent(t, 0, "", "docs", "search", term, "--view", "agent")
		if json.Unmarshal([]byte(raw), &got) != nil || len(got.Matches) == 0 || got.Matches[0].Operation != want {
			t.Fatalf("%s %s", term, raw)
		}
	}
}

func TestAgentCustomerPageAndTagSource(t *testing.T) {
	customer, _ := catalog.Find(customersOp)
	page := map[string]any{"items": []any{map[string]any{"customer_id": json.Number("42")}}, "total": json.Number("1"), "total_is_estimate": false}
	out, _, ok := agentResult(customer, CallInput{}, page, 200)
	if !ok || out["scope"].(map[string]any)["complete"] != true {
		t.Fatal(out)
	}
	if _, ok = agentPage(receiptsOp, "cursor", page, nil); ok {
		t.Fatal("missing receipt cursor accepted")
	}
	runAgent(t, 0, "", "invoke", tagHistoryOp, "--param", "customer_id=42", "--view", "agent", "--dry-run")
	runAgent(t, 2, "", "invoke", contactsOp, "--param", "channel_id=4", "--query", "limit=51", "--view", "agent", "--dry-run")
	runAgent(t, 2, "{\"customer_ids\":[42],\"add_tag_ids\":[1]}", "invoke", tagSubmitOp, "--input", "-", "--idempotency-key", "invalid key", "--view", "agent", "--dry-run")
}

func TestAgentLocalChecks(t *testing.T) {
	for _, tc := range []struct{ id, args, want string }{
		{archiveOp, "--param customer_id=42 --query start_at=invalid", "query.start_at"},
		{refundsOp, "--query offset=1000001", "maximum 1000000"},
		{customerOp, "", "path.customer_id"}, {customerOp, "--param customer_id=-1", "minimum"},
		{profileOp, "", "exactly one"}, {profileOp, "--query unionid=a --query external_userid=b", "exactly one"},
		{refundsOp, "--query order_no=private-value", "query.provider"}, {refundsOp, "--query provider=wechat", "query.order_no"},
		{receiptsOp, "--param plan_id=4 --query limit=51", "maximum 50"},
		{archiveOp, "--param customer_id=1 --query after_id=2", "watermark"},
		{statusOp, "--param operation_id=123", "original"},
	} {
		args := append([]string{"invoke", tc.id, "--view", "agent", "--dry-run"}, strings.Fields(tc.args)...)
		raw := runAgent(t, 2, "", args...)
		if !strings.Contains(raw, tc.want) || !strings.Contains(raw, "\"executed\":false") || strings.Contains(raw, "private-value") {
			t.Fatal(raw)
		}
	}
	runAgent(t, 0, "", "invoke", refundsOp, "--query", "order_no=demo", "--dry-run")
	runAgent(t, 0, "", "invoke", refundsOp, "--view", "agent", "--dry-run", "--query", "order_no=M7", "--query", "provider=wechat")
	runAgent(t, 2, "", "invoke", refundsOp, "--view", "typo", "--dry-run")
	runAgent(t, 4, "", "invoke", "admin.createAIAssistantPlan", "--view", "agent")
	runAgent(t, 2, `{"customer_ids":[1],"add_tag_ids":[3],"remove_tag_ids":[3]}`, "invoke", tagSubmitOp, "--input", "-", "--idempotency-key", "test-key-one", "--view", "agent", "--dry-run")
}

func agentServer(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewTLSServer(handler)
	transport := http.DefaultTransport
	http.DefaultTransport = srv.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = transport; srv.Close() })
	dir := t.TempDir()
	t.Setenv("AICRM_CLI_CONFIG_DIR", dir)
	t.Setenv("AICRM_CLI_NO_UPDATE_NOTIFIER", "1")
	t.Setenv("AICRM_CLI_TOKEN", "")
	file := filepath.Join(dir, "test.json")
	t.Setenv("AICRM_CLI_CREDENTIAL_FILE", file)
	raw, _ := json.Marshal(Credential{Origin: srv.URL, Kind: "human", Token: "acl_fixture", CSRF: "test-csrf"})
	if e := os.WriteFile(file, raw, 0600); e != nil {
		t.Fatal(e)
	}
	runAgent(t, 0, "", "profile", "add", "test", srv.URL)
}
func TestAgentPagingAndReceipts(t *testing.T) {
	for _, kind := range []string{"refund", "receipt", "archive", "repeated", "interrupted"} {
		t.Run(kind, func(t *testing.T) {
			requests := 0
			agentServer(t, func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.Method != "GET" || requests > 2 {
					t.Errorf("unexpected request")
					http.Error(w, "", 400)
					return
				}
				q := r.URL.Query()
				w.Header().Set("Content-Type", "application/json")
				switch kind {
				case "refund":
					if q.Get("provider") != "wechat" || q.Get("order_no") != "M7" || requests == 2 && q.Get("offset") != "1" {
						t.Error(q)
					}
					fmt.Fprintf(w, `{"items":[{"id":%d}],"offset":%d,"has_more":%t,"limit":1,"total":2}`, requests, requests-1, requests == 1)
				case "archive", "interrupted":
					if q.Get("q") != "example" {
						t.Error(q)
					}
					if requests == 1 {
						io.WriteString(w, `{"items":[{"id":77}],"next":{"after_id":77,"after_at":"2026-11-02T00:00:00Z","watermark":"2026-11-03T00:00:00Z"}}`)
						return
					}
					if q.Get("after_id") != "77" || q.Get("after_at") != "2026-11-02T00:00:00Z" || q.Get("watermark") != "2026-11-03T00:00:00Z" {
						t.Error(q)
					}
					if kind == "interrupted" {
						http.Error(w, "", 500)
						return
					}
					io.WriteString(w, `{"items":[],"next":null}`)
				default:
					if q.Has("live") || requests == 2 && q.Get("cursor") != "page-2" {
						t.Error(q)
					}
					if requests == 1 {
						rows := []map[string]any{}
						for i := 1; i <= 50; i++ {
							rows = append(rows, map[string]any{"recipient_id": i, "local_execution_state": "provider_accepted"})
						}
						json.NewEncoder(w).Encode(map[string]any{"items": rows, "next_cursor": "page-2"})
						return
					}
					cursor := ""
					if kind == "repeated" {
						cursor = "page-2"
					}
					fmt.Fprintf(w, `{"items":[{"recipient_id":51,"local_execution_state":"outcome_unknown","receipt":{"query_state":"failed"}}],"next_cursor":"%s"}`, cursor)
				}
			})
			args := []string{receiptsOp, "--param", "plan_id=123"}
			if kind == "refund" {
				args = []string{refundsOp, "--query", "provider=wechat", "--query", "order_no=M7", "--query", "limit=1"}
			}
			if kind == "archive" || kind == "interrupted" {
				args = []string{archiveOp, "--param", "customer_id=42", "--query", "q=example"}
			}
			want := 0
			if kind == "repeated" || kind == "interrupted" {
				want = 1
			}
			raw := runAgent(t, want, "", append([]string{"invoke", "--view", "agent", "--all"}, args...)...)
			if requests != 2 || strings.Contains(raw, `"end_of_pagination":true`) != (want == 0) || !strings.Contains(raw, `"complete":false`) {
				t.Fatal(requests, raw)
			}
			if kind == "receipt" && (!strings.Contains(raw, `"provider_accepted":50`) || !strings.Contains(raw, `"outcome_unknown":1`) || !strings.Contains(raw, `"failed":1`)) {
				t.Fatal(raw)
			}
		})
	}
}

func TestAgentTagPreviewAndUnknown(t *testing.T) {
	calls := 0
	agentServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "POST" || r.Header.Get("Idempotency-Key") != "test-tag-key" {
			t.Error("invalid submission")
		}
		w.Header().Set("Content-Type", "application/json")
		if calls == 1 {
			if !strings.Contains(r.URL.Path, "preview") {
				t.Error("unexpected write")
			}
			io.WriteString(w, `{"state":"preview","lines":[{"state":"rejected","reject_reason":"ineligible"}]}`)
			return
		}
		http.Error(w, "", 503)
	})
	args := []string{"--input", "-", "--idempotency-key", "test-tag-key", "--view", "agent"}
	body := `{"customer_ids":[1],"add_tag_ids":[3]}`
	preview := runAgent(t, 0, body, append([]string{"invoke", tagPreviewOp}, args...)...)
	if calls != 1 || !strings.Contains(preview, "ineligible") {
		t.Fatal(preview)
	}
	raw := runAgent(t, 7, body, append([]string{"invoke", tagSubmitOp}, args...)...)
	if calls != 2 || !strings.Contains(raw, "outcome_unknown") || strings.Contains(raw, "test-tag-key") {
		t.Fatal(raw)
	}
}

func TestAgentFiltersAndIdentity(t *testing.T) {
	tests := []struct {
		id   string
		q    map[string]string
		want string
	}{
		{customersOp, map[string]string{"keyword": "private-fixture", "phone": "private-fixture"}, "[redacted]"},
		{profileOp, map[string]string{"external_userid": "private-fixture"}, "[redacted]"},
		{ordersOp, map[string]string{"created_from": "2026-12-13", "customer_id": "42"}, "2026-12-13"},
		{refundsOp, map[string]string{"provider": "wechat", "order_no": "M7"}, "merchant_order_no"},
	}
	for _, tc := range tests {
		op, _ := catalog.Find(tc.id)
		out, _, _ := agentResult(op, CallInput{Query: tc.q}, map[string]any{"items": []any{}}, 200)
		b, _ := json.Marshal(out)
		if bytes.Contains(b, []byte("private-fixture")) || !bytes.Contains(b, []byte(tc.want)) {
			t.Fatal(string(b))
		}
	}
}

func TestAgentMachineEvidence(t *testing.T) {
	op, _ := catalog.Find(statusOp)
	result, _, _ := agentResult(op, CallInput{Parameters: map[string]string{"operation_id": "ai_review_plan:9"}}, map[string]any{"data": map[string]any{"operation_state": "outcome_unknown", "outcome_unknown_count": json.Number("2")}}, 200)
	evidence := result["evidence"].(map[string]any)
	if evidence["recipient_details_present"] != false || evidence["outcome_unknown_count"] != json.Number("2") {
		t.Fatal(result)
	}
}

func TestAgentTagHistoryIsBounded(t *testing.T) {
	op, _ := catalog.Find(tagHistoryOp)
	for _, tc := range []struct {
		limit   string
		want, n int
	}{{"", 20, 0}, {"1", 1, 1}, {"100", 100, 2}, {"100", 100, 100}} {
		out, delta, ok := agentResult(op, CallInput{Query: map[string]string{"limit": tc.limit}}, map[string]any{"items": make([]any, tc.n)}, 200)
		scope := out["scope"].(map[string]any)
		if !ok || delta != nil || out["next"] != nil || scope["complete"] != false || scope["has_more"] != nil || scope["total"] != nil || scope["unmatched_outcome"] != "unknown" || scope["limit"] != tc.want || scope["rows"] != tc.n || scope["limit_reached"] != (tc.n >= tc.want) {
			t.Fatal(out)
		}
	}
	runAgent(t, 2, "", "invoke", tagHistoryOp, "--view", "agent", "--param", "customer_id=42", "--query", "limit=101", "--dry-run")
}

func TestAgentTagOwnerBounds(t *testing.T) {
	body := "{\"customer_ids\":[1],\"add_tag_ids\":[1]}"
	ids := make([]int, 100)
	for i := range ids {
		ids[i] = i + 1
	}
	a, _ := json.Marshal(ids)
	for _, op := range []string{tagPreviewOp, tagSubmitOp} {
		run := func(want int, body, key string) {
			runAgent(t, want, body, "invoke", op, "--view", "agent", "--input", "-", "--dry-run", "--idempotency-key", key)
		}
		for _, n := range []int{7, 8, 160, 161, 200} {
			want := 2
			if n >= 8 && n <= 160 {
				want = 0
			}
			run(want, body, strings.Repeat("a", n))
		}
		run(2, body, strings.Repeat("界", 54))
		run(2, "{\"customer_ids\":[1],\"add_tag_ids\":[1],\"idempotency_key\":\""+strings.Repeat("界", 54)+"\"}", "")
		run(2, "{\"customer_ids\":[1,1],\"add_tag_ids\":[1]}", "fixture-key")
		run(2, "{\"customer_ids\":[1],\"remove_tag_ids\":[1,1]}", "fixture-key")
		run(2, "{\"customer_ids\":[1],\"add_tag_ids\":"+string(a)+",\"remove_tag_ids\":[101]}", "fixture-key")
		run(0, "{\"customer_ids\":[1],\"add_tag_ids\":"+string(a)+"}", "fixture-key")
	}
}

func TestAgentPhonePattern(t *testing.T) {
	var doc struct {
		Inputs map[string]struct {
			Pattern   string
			WriteOnly bool
		}
	}
	if json.Unmarshal([]byte(runAgent(t, 0, "", "docs", "operation", customersOp, "--view", "agent")), &doc) != nil || doc.Inputs["query.phone"].Pattern == "" || !doc.Inputs["query.phone"].WriteOnly {
		t.Fatal("phone constraints missing")
	}
	for _, v := range []string{"abcdefghijk", "12000000000", "1390000000", "1390000000x"} {
		out := runAgent(t, 2, "", "invoke", customersOp, "--query", "phone="+v, "--view", "agent", "--dry-run")
		if !strings.Contains(out, "query.phone") || strings.Contains(out, v) {
			t.Fatal("expected redacted phone error")
		}
	}
	runAgent(t, 0, "", "invoke", customersOp, "--query", "phone=13900000000", "--view", "agent", "--dry-run")
}

func TestAgentArchiveOwnerLimits(t *testing.T) {
	run := func(want int, qs ...string) {
		args := []string{"invoke", archiveOp, "--param", "customer_id=1", "--view", "agent", "--dry-run"}
		for _, q := range qs {
			args = append(args, "--query", q)
		}
		runAgent(t, want, "", args...)
	}
	const end = "end_at=2026-12-13T12:00:00Z"
	run(0, end, "watermark=2026-12-13T20:00:00+08:00", "message_type=text_2", "q="+strings.Repeat("界", 100))
	run(2, end, "watermark=2026-12-13T20:00:01+08:00")
	run(2, "message_type=Not_A_Type")
	run(0, "q="+strings.Repeat("界", 101))
	run(2, "q=   ")
	run(2, "staff_user_id=001")
	page := map[string]any{"next": map[string]any{"watermark": "2026-12-13T20:00:00+08:00", "after_id": json.Number("33"), "after_at": "2026-12-13T11:30:00Z"}}
	if _, ok := agentPage(archiveOp, "archive", page, map[string]string{"end_at": "2026-12-13T12:00:00Z"}); !ok {
		t.Fatal("same instant rejected")
	}
	if _, ok := agentPage(archiveOp, "archive", page, map[string]string{"end_at": "2026-12-13T12:00:01Z"}); ok {
		t.Fatal("scope change accepted")
	}
}

func TestAgentCanonicalOwnerIDs(t *testing.T) {
	for op, key := range map[string]string{customerOp: "customer_id", tagHistoryOp: "customer_id", archiveOp: "customer_id", receiptsOp: "plan_id"} {
		for _, value := range []string{"01", "+1"} {
			output := runAgent(t, 2, "", "invoke", op, "--param", key+"="+value, "--view", "agent", "--dry-run")
			if !strings.Contains(output, "path."+key) {
				t.Fatal(op, output)
			}
		}
		runAgent(t, 0, "", "invoke", op, "--param", key+"=1", "--view", "agent", "--dry-run")
	}
	runAgent(t, 0, "", "invoke", contactsOp, "--param", "channel_id=01", "--view", "agent", "--dry-run")
}
