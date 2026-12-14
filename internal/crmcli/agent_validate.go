package crmcli

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	catalog "github.com/qianlan33333-png/aicrm-cli/internal/clicatalog/port"
)

// The owners apply narrower limits than the generic catalog parameters.
// See payment/http.parseRefundListQuery and channel.HistoryHTTPHandler.contacts.
const maxRefundOffset = 1000000
const maxChannelContacts = 50

var archiveMessageType = regexp.MustCompile("^[a-z0-9_]{0,120}$")

func sameArchiveInstant(a, b string) bool {
	t, e := time.Parse(time.RFC3339Nano, a)
	u, f := time.Parse(time.RFC3339Nano, b)
	return e == nil && f == nil && t.Equal(u)
}

func agentInvalid(op catalog.Operation, field, reason string) error {
	g := agentGuides[op.ID]
	return &Failure{Code: "validation", Exit: 2, Message: reason, Result: map[string]any{
		"operation": op.ID, "field": field, "source": g.Source[field], "rule": g.Rule, "executed": false, "server_authorization_checked": false,
		"inspect": []string{"docs", "operation", op.ID, "--view", "agent"}}}
}

// Match the customer, archive and AI assistant handlers. Some other
// numeric fields (for example the channel path) allow decimal padding.
func agentCanonicalID(op, field string) bool {
	switch op {
	case customerOp, tagHistoryOp:
		return field == "path.customer_id"
	case archiveOp:
		return field == "path.customer_id" || field == "query.after_id" || field == "query.staff_user_id"
	case receiptsOp:
		return field == "path.plan_id"
	}
	return false
}

func agentValidate(op catalog.Operation, in CallInput) error {
	b := op.Binding
	defs := catalog.Load().Schemas
	allowed := map[string]bool{}
	for _, p := range b.Parameters {
		name, _ := p["name"].(string)
		loc, _ := p["in"].(string)
		if loc != "path" && loc != "query" {
			continue
		}
		field := loc + "." + name
		allowed[field] = true
		v, ok := in.Query[name]
		if loc == "path" {
			v, ok = in.Parameters[name]
		}
		if !ok {
			if p["required"] == true {
				return agentInvalid(op, field, "required parameter missing: "+field)
			}
			continue
		}
		schema, _ := p["schema"].(map[string]any)
		s, err := resolveParameterSchema(schema, defs)
		if err != nil {
			return err
		}
		var n int64
		switch s["type"] {
		case "integer":
			n, err = strconv.ParseInt(v, 10, 64)
			if err != nil {
				return agentInvalid(op, field, "expected integer")
			}
			if agentCanonicalID(op.ID, field) && strconv.FormatInt(n, 10) != v {
				return agentInvalid(op, field, "use canonical decimal digits for the ID")
			}
			if reason := agentBounds(n, s, "minimum", "maximum"); reason != "" {
				return agentInvalid(op, field, reason)
			}
		case "string":
			if pattern, ok := s["pattern"].(string); ok {
				match, e := regexp.MatchString(pattern, v)
				if e != nil {
					return agentInvalid(op, field, "cannot verify catalog pattern")
				}
				if !match {
					return agentInvalid(op, field, "expected format "+pattern)
				}
			}
			if s["format"] == "date-time" || s["format"] == "date" {
				layout := time.RFC3339Nano
				if s["format"] == "date" {
					layout = time.DateOnly
				}
				if _, e := time.Parse(layout, v); e != nil {
					return agentInvalid(op, field, "expected "+layout)
				}
			}
			if reason := agentBounds(int64(utf8.RuneCountInString(v)), s, "minLength", "maxLength"); reason != "" {
				return agentInvalid(op, field, reason)
			}
		case "boolean":
			if v != "true" && v != "false" {
				return agentInvalid(op, field, "expected true or false")
			}
		}
		if values, ok := s["enum"].([]any); ok {
			match := false
			for _, choice := range values {
				if fmt.Sprint(choice) == v {
					match = true
					break
				}
			}
			if !match {
				return agentInvalid(op, field, fmt.Sprint("expected one of ", values))
			}
		}
	}
	if op.ID == statusOp {
		allowed["path.operation_id"] = true
		id := in.Parameters["operation_id"]
		n, e := strconv.ParseInt(strings.TrimPrefix(id, "ai_review_plan:"), 10, 64)
		if e != nil || n <= 0 || id != "ai_review_plan:"+strconv.FormatInt(n, 10) {
			return agentInvalid(op, "path.operation_id", "use the original ai_review_plan operation ID")
		}
	}
	for k := range in.Parameters {
		if !allowed["path."+k] {
			return agentInvalid(op, "path", "unexpected path argument; use the listed path fields")
		}
	}
	for k := range in.Query {
		if !allowed["query."+k] {
			return agentInvalid(op, "query", "unexpected query argument; use the listed query fields")
		}
	}
	q := in.Query
	switch op.ID {
	case contactsOp:
		if n, _ := strconv.ParseInt(q["limit"], 10, 64); n > maxChannelContacts {
			return agentInvalid(op, "query.limit", "maximum 50")
		}
	case profileOp:
		if len(q) != 1 || (strings.TrimSpace(q["external_userid"]) == "" && strings.TrimSpace(q["unionid"]) == "") {
			return agentInvalid(op, "query.external_userid|query.unionid", "provide exactly one scoped external_userid or unionid")
		}
	case refundsOp:
		if n, _ := strconv.ParseInt(q["offset"], 10, 64); n > maxRefundOffset {
			return agentInvalid(op, "query.offset", "maximum 1000000")
		}
		p, hasProvider := q["provider"]
		num, hasOrder := q["order_no"]
		if hasOrder && (!hasProvider || p == "all" || p == "") {
			return agentInvalid(op, "query.provider", "a specific payment provider is required with order_no")
		}
		if hasOrder && strings.TrimSpace(num) == "" || hasProvider && p != "all" && !hasOrder || len(num) > 200 {
			return agentInvalid(op, "query.order_no", "use a nonempty merchant order number up to 200 bytes with a specific provider")
		}
	case archiveOp:
		if q["end_at"] != "" && q["watermark"] != "" && !sameArchiveInstant(q["end_at"], q["watermark"]) {
			return agentInvalid(op, "query.watermark", "watermark and end_at must represent the same instant")
		}
		if !archiveMessageType.MatchString(q["message_type"]) {
			return agentInvalid(op, "query.message_type", "use up to 120 lowercase ASCII letters, digits or underscores")
		}
		if v, present := q["q"]; present && strings.TrimSpace(v) == "" {
			return agentInvalid(op, "query.q", "omit q for all messages, or specify nonblank search text")
		}
		for _, k := range []string{"end_at", "watermark"} {
			if q[k] != "" && q["start_at"] != "" {
				from, _ := time.Parse(time.RFC3339Nano, q["start_at"])
				to, _ := time.Parse(time.RFC3339Nano, q[k])
				if from.After(to) {
					return agentInvalid(op, "query.start_at", "start_at exceeds end of authorized interval")
				}
			}
		}
		_, a := q["after_at"]
		_, b := q["after_id"]
		if a != b || a && (q["watermark"] == "" || q["after_at"] == "" || q["after_id"] == "") {
			return agentInvalid(op, "query.after_at", "continue with the original next.watermark, next.after_at and next.after_id")
		}
	case tagPreviewOp, tagSubmitOp:
		return validateAgentTags(op, in, defs)
	}
	return nil
}

func agentBounds(n int64, s map[string]any, min, max string) string {
	if v, ok := s[min].(float64); ok && n < int64(v) {
		return fmt.Sprint(min, " ", v)
	}
	if v, ok := s[max].(float64); ok && n > int64(v) {
		return fmt.Sprint(max, " ", v)
	}
	return ""
}

func validateAgentTags(op catalog.Operation, in CallInput, defs map[string]any) error {
	var body map[string]any
	if StrictJSON(in.Body, &body) != nil || body == nil {
		return agentInvalid(op, "body", "provide a tag request object via --input")
	}
	schema, _ := defs["CustomerTagCommandRequest"].(map[string]any)
	properties, _ := schema["properties"].(map[string]any)
	seen := map[string]bool{}
	changes := 0
	for _, k := range []string{"customer_ids", "add_tag_ids", "remove_tag_ids"} {
		field := "body." + k
		values, ok := body[k].([]any)
		if _, present := body[k]; !present && k != "customer_ids" {
			continue
		}
		if !ok {
			return agentInvalid(op, field, "expected an array of positive IDs")
		}
		spec, _ := properties[k].(map[string]any)
		if reason := agentBounds(int64(len(values)), spec, "minItems", "maxItems"); reason != "" {
			return agentInvalid(op, field, reason)
		}
		unique := make(map[int64]bool, len(values))
		for _, v := range values {
			number, ok := v.(json.Number)
			n, err := number.Int64()
			if !ok || err != nil || n <= 0 {
				return agentInvalid(op, field, "expected positive integer IDs")
			}
			if unique[n] {
				return agentInvalid(op, field, "duplicate ID")
			}
			unique[n] = true
			if k == "add_tag_ids" {
				seen[number.String()] = true
			}
			if k == "remove_tag_ids" && seen[number.String()] {
				return agentInvalid(op, field, "cannot add and remove the same tag")
			}
		}
		if k != "customer_ids" {
			changes += len(values)
		}
	}
	if changes > 100 {
		return agentInvalid(op, "body.add_tag_ids|body.remove_tag_ids", "maximum 100 changes combined")
	}
	if changes == 0 {
		return agentInvalid(op, "body.add_tag_ids|body.remove_tag_ids", "specify a change")
	}
	normalized, err := normalizeTagCommandKey(op, in)
	if err != nil {
		return agentInvalid(op, "idempotency_key", err.Error())
	}
	// validTagCommand checks the normalized key as both SourceRef and
	// IdempotencyKey, including keys supplied only by the header.
	key := normalized.IdempotencyKey
	if len(key) < 8 || len(key) > 160 || strings.IndexFunc(key, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) >= 0 {
		return agentInvalid(op, "idempotency_key", "expected 8-160 bytes without spaces or controls")
	}
	if k, ok := body["idempotency_key"].(string); ok {
		spec, _ := properties["idempotency_key"].(map[string]any)
		if reason := agentBounds(int64(utf8.RuneCountInString(k)), spec, "minLength", "maxLength"); reason != "" {
			return agentInvalid(op, "idempotency_key", reason)
		}
	}
	return nil
}
