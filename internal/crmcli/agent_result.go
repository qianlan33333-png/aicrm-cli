package crmcli

import (
	"encoding/json"
	"reflect"
	"strconv"
	"time"

	catalog "github.com/qianlan33333-png/aicrm-cli/internal/clicatalog/port"
)

// Continuations are query deltas, never replacements for the original filters.
// No query values or credentials are copied into diagnostic messages.
func agentPage(id, kind string, m map[string]any, q map[string]string) (map[string]string, bool) {
	switch kind {
	case "cursor":
		v, exists := m["next_cursor"]
		// customer/app.Page uses omitempty for an exhausted cursor. Do not
		// generalize omission to APIs that require a cursor even on the last page.
		if !exists && id == customersOp {
			_, hasTotal := m["total"].(json.Number)
			_, hasEstimate := m["total_is_estimate"].(bool)
			return nil, hasTotal && hasEstimate
		}
		if !exists {
			return nil, false
		}
		token, ok := v.(string)
		if !ok && v != nil {
			return nil, false
		}
		if more, present := m["has_more"]; present && more != (token != "") {
			return nil, false
		}
		if token == "" {
			return nil, true
		}
		return map[string]string{"cursor": token}, true
	case "offset":
		more, ok := m["has_more"].(bool)
		offset, valid := m["offset"].(json.Number)
		expected := q["offset"]
		if expected == "" {
			expected = "0"
		}
		start, e := offset.Int64()
		rows, itemsOK := m["items"].([]any)
		if !ok || !valid || e != nil || offset.String() != expected || !itemsOK {
			return nil, false
		}
		if !more {
			return nil, true
		}
		if len(rows) == 0 {
			return nil, false
		}
		return map[string]string{"offset": strconv.FormatInt(start+int64(len(rows)), 10)}, true
	case "archive":
		v, exists := m["next"]
		if !exists {
			return nil, false
		}
		if v == nil {
			return nil, true
		}
		cursor, _ := v.(map[string]any)
		watermark, _ := cursor["watermark"].(string)
		after, _ := cursor["after_at"].(string)
		id, _ := cursor["after_id"].(json.Number)
		n, e := id.Int64()
		if watermark == "" || after == "" || e != nil || n < 1 {
			return nil, false
		}
		for _, field := range []string{"watermark", "end_at"} {
			if v := q[field]; v != "" && !sameArchiveInstant(v, watermark) {
				return nil, false
			}
		}
		if _, err := time.Parse(time.RFC3339Nano, watermark); err != nil {
			return nil, false
		}
		if _, err := time.Parse(time.RFC3339Nano, after); err != nil {
			return nil, false
		}
		return map[string]string{"watermark": watermark, "after_at": after, "after_id": id.String()}, true
	}
	return nil, false
}

func agentEvidence(id string, m map[string]any, q map[string]string) map[string]any {
	evidence := map[string]any{"source": "crm", "interpretation": agentGuides[id].Rule}
	if id == refundsOp {
		evidence["source"] = "local_refunds"
		evidence["refund_amount_total_unit"] = "currency_minor_units"
	}
	if id == statusOp {
		evidence["outcome_unknown_count"] = m["outcome_unknown_count"]
		_, ok := m["recipients"].([]any)
		evidence["recipient_details_present"] = ok
	}
	if id != receiptsOp {
		return evidence
	}
	evidence["source"] = "local_receipts"
	evidence["live_requested"] = q["live"] == "true"
	rows, ok := m["items"].([]any)
	if !ok {
		return evidence
	}
	counts := map[string]int{}
	queries := map[string]int{}
	seen := map[json.Number]bool{}
	for _, item := range rows {
		row, _ := item.(map[string]any)
		key, _ := row["recipient_id"].(json.Number)
		n, err := key.Int64()
		if err != nil || n <= 0 || seen[key] {
			evidence["ambiguous_rows"] = true
			return evidence
		}
		seen[key] = true
		state, _ := row["local_execution_state"].(string)
		switch state {
		case "not_accepted", "accepted", "queued", "attempted", "provider_accepted", "retryable_failed", "final_failed", "delivery_proven", "outcome_unknown", "reconciled":
		default:
			state = "unclassified"
		}
		counts[state]++
		r, _ := row["receipt"].(map[string]any)
		query, _ := r["query_state"].(string)
		switch query {
		case "observed", "failed", "no_provider_task", "not_requested":
		default:
			query = "unclassified"
		}
		queries[query]++
	}
	evidence["page_local_execution_counts"] = counts
	evidence["page_query_counts"] = queries
	return evidence
}

func agentResult(op catalog.Operation, in CallInput, raw map[string]any, httpStatus int) (map[string]any, map[string]string, bool) {
	g := agentGuides[op.ID]
	m := raw
	if data, ok := raw["data"].(map[string]any); ok {
		m = data
	}
	subject := map[string]any{}
	for _, k := range []string{"customer_id", "plan_id", "channel_id", "operation_id"} {
		if v, ok := in.Parameters[k]; ok {
			subject[k] = v
		}
	}
	if v := in.Query["customer_id"]; v != "" {
		subject["customer_id"] = v
	}
	scope := map[string]any{"kind": "response"}
	// Allow only business references and bounded selectors. Free text, phone,
	// cursor values and scoped external identities are never mirrored here.
	filters := map[string]string{}
	for k, v := range in.Query {
		switch k {
		case "order_no", "provider", "customer_id", "product_id", "channel_id", "limit", "offset", "live", "created_from", "created_to", "start_at", "end_at", "watermark", "after_at", "after_id", "chat_type", "direction", "status", "include_archived":
			filters[k] = v
		default:
			filters[k] = "[redacted]"
		}
	}
	scope["filters"] = filters
	if op.ID == tagHistoryOp {
		// The owner returns newest-first LIMIT N without a total or cursor.
		// Even an empty window cannot disprove an unknown submission.
		limit := 20
		if v := in.Query["limit"]; v != "" {
			limit, _ = strconv.Atoi(v)
		}
		scope["kind"] = "recent_commands"
		scope["limit"] = limit
		scope["complete"] = false
		scope["has_more"] = nil
		scope["total"] = nil
		scope["reason"] = "bounded_history_without_continuation"
		scope["unmatched_outcome"] = "unknown"
		if rows, ok := m["items"].([]any); ok {
			scope["rows"] = len(rows)
			scope["limit_reached"] = len(rows) >= limit
		}
	}
	if op.ID == refundsOp && in.Query["order_no"] != "" {
		subject["merchant_order_no"] = in.Query["order_no"]
		subject["provider"] = in.Query["provider"]
	}
	var next any
	if len(g.Next) > 0 {
		next = g.Next
	}
	evidence := agentEvidence(op.ID, m, in.Query)
	out := map[string]any{"command": map[string]any{"operation": op.ID, "http_status": httpStatus, "response_received": true, "request_id": raw["request_id"]}, "subject": subject, "scope": scope, "result": raw, "evidence": evidence}
	var delta map[string]string
	valid := true
	if g.Page != "" {
		scope["kind"] = "page"
		scope["total"] = m["total"]
		scope["total_is_estimate"] = m["total_is_estimate"]
		rows, ok := m["items"].([]any)
		if op.ID == channelsOp {
			rows, ok = m["channels"].([]any)
		}
		if ok {
			scope["rows"] = len(rows)
		}
		delta, valid = agentPage(op.ID, g.Page, m, in.Query)
		valid = valid && ok && evidence["ambiguous_rows"] != true
		if delta != nil && len(rows) == 0 {
			valid = false
		}
		scope["has_more"] = nil
		if valid {
			scope["has_more"] = delta != nil
		}
		scope["complete"] = valid && delta == nil && in.Query["cursor"] == "" && in.Query["after_id"] == "" && (in.Query["offset"] == "" || in.Query["offset"] == "0")
		if !valid {
			next = nil
			scope["reason"] = "unverified_page"
		} else if delta != nil {
			next = map[string]any{"operation": op.ID, "preserve_filters": true, "query_delta": delta}
		}
		// Drop identical aliases only. Never discard unexpected or divergent data.
		alias := map[string]string{ordersOp: "orders", refundsOp: "refunds", channelsOp: "channels"}[op.ID]
		if alias != "" && ok && reflect.DeepEqual(m[alias], m["items"]) {
			if op.ID == channelsOp {
				delete(m, "items")
			} else {
				delete(m, alias)
			}
		}
	}
	out["next"] = next
	return out, delta, valid
}

func agentRecovery(err *Failure) string {
	switch err.Code {
	case "authentication":
		return "Check auth status for the original profile. Do not switch credentials."
	case "permission":
		if err.Status == 403 {
			return "Check auth can-i for this resource. Do not switch identity."
		}
		return "Inspect the identity required by docs operation. Do not switch credentials."
	case "configuration":
		return "Inspect profile list and select the intended profile."
	case "outcome_unknown":
		return "Preserve the original key. Read original evidence only. Never resubmit."
	case "partial":
		return "Inspect individual outcomes. Do not replay the batch."
	case "update_required":
		return "Follow the existing version readback procedure. Never replay one-time input."
	}
	switch err.Status {
	case 401:
		return "Check auth status for the original profile."

	case 409:
		return "Read current resource and version before deciding."
	}
	return "Inspect the operation contract and original evidence before any further action."
}
