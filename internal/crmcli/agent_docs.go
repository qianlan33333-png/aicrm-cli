package crmcli

import (
	"sort"
	"strings"

	catalog "github.com/qianlan33333-png/aicrm-cli/internal/clicatalog/port"
	"github.com/spf13/cobra"
)

// Keep domain decisions separate from generated transport metadata. Relations
// describe a selected record, never an instruction to run a second command.
type agentLink struct {
	Operation string            `json:"operation"`
	Inputs    map[string]string `json:"inputs"`
}
type agentGuide struct {
	Purpose string            `json:"purpose"`
	Rule    string            `json:"rule"`
	Source  map[string]string `json:"sources,omitempty"`
	Next    []agentLink       `json:"next_read,omitempty"`
	Page    string            `json:"pagination,omitempty"`
}

const (
	customersOp    = "admin.listCustomers"
	customerOp     = "admin.getCustomer360"
	profileOp      = "admin.getAiProfile"
	ordersOp       = "admin.listLegacyOrders"
	refundsOp      = "admin.listLegacyRefunds"
	plansOp        = "admin.listAIAssistantPlans"
	receiptsOp     = "admin.listAIAssistantExecutionReceipts"
	statusOp       = "operation.get"
	channelsOp     = "admin.listChannels"
	contactsOp     = "admin.listChannelContacts"
	archiveOp      = "admin.listCustomerMessageArchive"
	tagPreviewOp   = "admin.previewCustomerTagCommand"
	tagSubmitOp    = "admin.acceptCustomerTagCommand"
	tagHistoryOp   = "admin.listCustomerTagCommands"
	customerSource = "admin.listCustomers items[].customer_id (unique authorized match, not customer_number)"
)

var agentGuides = map[string]agentGuide{
	customersOp: {Purpose: "Find customer candidates", Rule: "Select a unique authorized match. Names can collide across pages. Check total_is_estimate. Never provision or merge.", Page: "cursor",
		Next: []agentLink{{customerOp, map[string]string{"path.customer_id": "items[].customer_id"}}, {ordersOp, map[string]string{"query.customer_id": "items[].customer_id"}}, {archiveOp, map[string]string{"path.customer_id": "items[].customer_id"}}}},
	customerOp: {Purpose: "Read customer 360 archive and CRM profile", Rule: "Existing customer only. For stored sidebar AI profile see admin.getAiProfile and its separate identity requirements.", Source: map[string]string{"path.customer_id": customerSource}},
	profileOp:  {Purpose: "Read stored sidebar AI profile", Rule: "Supply exactly one scoped external_userid or unionid. No refresh, generation or provisioning. Empty fields do not prove identity failure.", Source: map[string]string{"query.external_userid": "verified contact in current enterprise", "query.unionid": "verified identity in current open platform scope"}},
	ordersOp: {Purpose: "Find orders for the selected customer", Rule: "Use the same selected row for provider and merchant_order_no. Never pass source order_no or transaction_id to refund lookup. Stop on unsupported external_history. Do not double count orders alias.", Source: map[string]string{"query.customer_id": customerSource}, Page: "cursor",
		Next: []agentLink{{refundsOp, map[string]string{"query.provider": "items[].provider", "query.order_no": "items[].merchant_order_no"}}}},
	refundsOp:    {Purpose: "Read local payment refund records", Rule: "For one payment require provider + merchant order number from the same row. Never broaden on missing scope. Unfiltered listing omits both or uses provider=all. refund_amount_total is in currency minor units. Keep completed, pending, unknown and failed amounts separate. Local state and external_effect_state do not prove funds received.", Page: "offset", Source: map[string]string{"query.order_no": "admin.listLegacyOrders items[].merchant_order_no", "query.provider": "admin.listLegacyOrders items[].provider"}},
	plansOp:      {Purpose: "Find historical AI assistant plans", Rule: "Use one original plan. Saved records or counts do not prove delivery.", Page: "cursor", Next: []agentLink{{receiptsOp, map[string]string{"path.plan_id": "items[].id"}}}},
	receiptsOp:   {Purpose: "Check individual AI plan execution receipts and delivery evidence", Rule: "Local by default. live=true reads the provider only on explicit request. Query failure is not delivery failure. Never resend.", Page: "cursor", Source: map[string]string{"path.plan_id": "admin.listAIAssistantPlans items[].id"}},
	statusOp:     {Purpose: "Read original machine operation status", Rule: "Keep original machine authorization. Missing recipients are unknown. Acceptance is not delivery.", Source: map[string]string{"path.operation_id": "ai.review_plan.create data.operation_id, never derive from plan_id"}},
	channelsOp:   {Purpose: "Find acquisition channels", Rule: "Select the intended channel. Do not treat names as IDs.", Page: "cursor", Next: []agentLink{{contactsOp, map[string]string{"path.channel_id": "channels[].id"}}}},
	contactsOp:   {Purpose: "List recent channel contacts", Rule: "Recent scope only. Not lifetime totals or proof of welcome delivery.", Page: "cursor", Source: map[string]string{"path.channel_id": "admin.listChannels channels[].id"}},
	archiveOp:    {Purpose: "Read customer message archive", Rule: "Preserve filters and all three continuation fields. If present, end_at and watermark must represent the same instant. Use canonical decimal IDs. A partial page cannot establish absence.", Page: "archive", Source: map[string]string{"path.customer_id": customerSource}},
	tagPreviewOp: {Purpose: "Preview customer tag changes", Rule: "Eligibility only. Use the original idempotency key. Stop after preview unless explicitly authorized to submit.", Source: map[string]string{"body.customer_ids": customerSource}},
	tagSubmitOp:  {Purpose: "Submit authorized customer tag changes", Rule: "Requires explicit authorization and the original idempotency key. Inspect each line. Never repeat an unknown submission. Match only the original command in history.", Source: map[string]string{"body.customer_ids": customerSource}, Next: []agentLink{{tagHistoryOp, map[string]string{"path.customer_id": "lines[].customer_id"}}}},
	tagHistoryOp: {Purpose: "Check customer tag command history", Rule: "Newest commands only (default 20, max 100). No total or continuation. Match original command ID and per-customer state. Similar targets or time are insufficient. Missing or unmatched means unknown. Never resubmit.", Source: map[string]string{"path.customer_id": customerSource}},
}

func agentEnabled(cmd *cobra.Command) bool {
	v, _ := cmd.Flags().GetString("view")
	return v == "agent"
}

func agentFlag(c *cobra.Command) {
	c.Flags().String("view", "", "agent for concise CRM task guidance and result evidence")
}

// The independent distribution already owns docs including official references.
// Preserve its unflagged implementation, and expose the same agent view in V4.
func addAgentDocs(root *cobra.Command, o *Options) {
	find := func(parent *cobra.Command, name string) *cobra.Command {
		for _, c := range parent.Commands() {
			if c.Name() == name {
				return c
			}
		}
		return nil
	}
	docs := find(root, "docs")
	if docs == nil {
		docs = &cobra.Command{Use: "docs", Short: "Offline CRM task discovery"}
		root.AddCommand(docs)
	}
	for _, name := range []string{"search", "operation"} {
		c := find(docs, name)
		if c == nil {
			c = &cobra.Command{Use: name + " QUERY", Args: cobra.ExactArgs(1)}
			docs.AddCommand(c)
		}
		legacy := c.RunE
		agentFlag(c)
		c.RunE = func(cmd *cobra.Command, args []string) error {
			if legacy != nil && !agentEnabled(cmd) {
				return legacy(cmd, args)
			}
			if name == "search" {
				return o.print(agentSearch(args[0]))
			}
			op, ok := catalog.Find(args[0])
			if !ok {
				return fail("not_found", "unknown operation ID; use docs search", 2)
			}
			return o.print(agentDescription(op))
		}
	}
}

func agentSummary(op catalog.Operation) map[string]any {
	g, ok := agentGuides[op.ID]
	purpose := g.Purpose
	if !ok {
		purpose = op.Summary
	}
	row := map[string]any{"operation": op.ID, "purpose": purpose, "guided": ok, "execution": op.Execution, "binding": op.Binding != nil}
	if b := op.Binding; b != nil {
		row["auth"] = b.Auth
		row["scope"] = b.EffectiveScope()
		row["method"] = b.Method
	}
	return row
}

func agentSearch(q string) map[string]any {
	matches := []map[string]any{}
	refs := []string{}
	terms := strings.Fields(strings.ToLower(q))
	for _, op := range catalog.Load().Operations {
		hay := strings.ToLower(strings.Join([]string{op.ID, op.Group, op.Module, op.Command, op.Summary, agentGuides[op.ID].Purpose}, " "))
		match := len(terms) > 0
		for _, t := range terms {
			if !strings.Contains(hay, t) {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		if op.Binding == nil {
			refs = append(refs, op.ID)
			continue
		}
		matches = append(matches, agentSummary(op))
	}
	rank := func(m map[string]any) int {
		if strings.EqualFold(m["operation"].(string), strings.TrimSpace(q)) {
			return -1
		}
		n := 0
		if m["scope"] != "read" {
			n += 2
		}
		if m["guided"] != true {
			n++
		}
		return n
	}
	sort.SliceStable(matches, func(i, j int) bool { return rank(matches[i]) < rank(matches[j]) })
	return map[string]any{"matches": matches, "count": len(matches), "reference_only": refs, "authorization_checked": false, "network_requests": 0}
}

func agentDescription(op catalog.Operation) map[string]any {
	row := agentSummary(op)
	row["authorization_checked"] = false
	if g, ok := agentGuides[op.ID]; ok {
		row["rule"] = g.Rule
		if g.Source != nil {
			row["sources"] = g.Source
		}
		if g.Next != nil {
			row["next_read"] = g.Next
		}
		if g.Page != "" {
			row["pagination"] = g.Page
		}
	} else {
		row["guidance"] = "No task-specific rules. Inspect the full operation contract before use."
	}
	b := op.Binding
	if b == nil {
		return row
	}
	fields := map[string]any{}
	defs := catalog.Load().Schemas
	for _, p := range b.Parameters {
		name, _ := p["name"].(string)
		loc, _ := p["in"].(string)
		if name == "" {
			continue
		}
		s, _ := p["schema"].(map[string]any)
		if resolved, e := resolveParameterSchema(s, defs); e == nil {
			s = resolved
		}
		spec := map[string]any{}
		for _, k := range []string{"type", "minimum", "maximum", "minLength", "maxLength", "enum", "default", "format", "pattern", "writeOnly"} {
			if v, ok := s[k]; ok {
				spec[k] = v
			}
		}
		if p["required"] == true {
			spec["required"] = true
		}
		if agentCanonicalID(op.ID, loc+"."+name) {
			spec["canonical_decimal"] = true
		}
		fields[loc+"."+name] = spec
	}
	if op.ID == refundsOp {
		if spec, ok := fields["query.offset"].(map[string]any); ok {
			spec["maximum"] = maxRefundOffset
		}
	}
	if op.ID == contactsOp {
		if spec, ok := fields["query.limit"].(map[string]any); ok {
			spec["maximum"] = maxChannelContacts
			spec["default"] = 20
		}
	}
	if op.ID == archiveOp {
		if f, ok := fields["query.message_type"].(map[string]any); ok {
			f["pattern"] = archiveMessageType.String()
		}
		if f, ok := fields["query.q"].(map[string]any); ok {
			f["maxBytes"] = 300
			f["trimmed"] = true
		}
	}
	if op.ID == statusOp {
		fields["path.operation_id"] = map[string]any{"type": "string", "required": true}
	}
	if b.Capability != "" {
		row["capability"] = b.Capability
	}
	if b.Body != nil {
		row["body"] = b.Body
		row["body_required"] = b.BodyRequired
	}
	if op.ID == tagPreviewOp || op.ID == tagSubmitOp {
		row["body"] = defs["CustomerTagCommandRequest"]
		row["idempotency_required"] = true
		row["key_rule"] = "Original key, 8-160 UTF-8 bytes, no spaces or controls. Body field also has its own length limit."
		if h, ok := fields["header.Idempotency-Key"].(map[string]any); ok {
			h["maxLength"] = 160
			h["minBytes"], h["maxBytes"] = 8, 160
			delete(h, "minLength") // Multi-byte values may have fewer than 8 characters.
		}
		row["target_rule"] = "Distinct customer IDs. Add and remove at most 100 tags combined, with no duplicate or overlapping tag IDs."
	}
	row["inputs"] = fields
	if _, ok := agentGuides[op.ID]; ok {
		args := []string{"invoke", op.ID, "--view", "agent", "--dry-run"}
		for _, p := range b.Parameters {
			if p["required"] == true {
				n, _ := p["name"].(string)
				if p["in"] == "path" {
					args = append(args, "--param", n+"=<"+n+">")
				}
				if p["in"] == "query" {
					args = append(args, "--query", n+"=<"+n+">")
				}
			}
		}
		switch op.ID {
		case statusOp:
			args = append(args, "--param", "operation_id=<original_operation_id>")
		case customersOp, plansOp:
			args = append(args, "--query", "keyword=<keyword>")
		case ordersOp:
			args = append(args, "--query", "customer_id=<customer_id>")
		case refundsOp:
			args = append(args, "--query", "provider=<provider>", "--query", "order_no=<merchant_order_no>")
		case profileOp:
			args = append(args, "--query", "external_userid=<scoped_contact>")
		case tagPreviewOp, tagSubmitOp:
			args = append(args, "--input", "-", "--idempotency-key", "<original_key>")
		}
		row["example_args"] = args
	}
	return row
}
