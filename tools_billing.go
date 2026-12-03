package main

// Billing operations (Slide API v1.53.0 /v1/billing/*), exposed on
// slide_admin. All are reads (`billing:read`); the *_pdf operations save
// the document to a local directory and return its path, never its bytes.

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"time"
)

var billingOperationEnums = []string{
	"list_invoices", "get_invoice_pdf",
	"list_credit_memos", "get_credit_memo_pdf",
	"list_quotes", "get_quote_pdf",
	"list_subscriptions",
}

func billingOperations() ToolOperations {
	return ToolOperations{
		"list_invoices":       handleBillingInvoices,
		"get_invoice_pdf":     billingPDFHandler("invoice", "invoice_id"),
		"list_credit_memos":   handleBillingCreditMemos,
		"get_credit_memo_pdf": billingPDFHandler("credit_memo", "credit_memo_id"),
		"list_quotes":         handleBillingQuotes,
		"get_quote_pdf":       billingPDFHandler("quote", "quote_id"),
		"list_subscriptions":  handleBillingSubscriptions,
	}
}

func billingSchemaProperties() map[string]interface{} {
	return map[string]interface{}{
		"invoice_id": map[string]interface{}{
			"type":        "string",
			"description": "Invoice ID from `list_invoices` (e.g. `in_...`). Required for `get_invoice_pdf`.",
		},
		"credit_memo_id": map[string]interface{}{
			"type":        "string",
			"description": "Credit memo ID from `list_credit_memos` (e.g. `cn_...`). Required for `get_credit_memo_pdf`.",
		},
		"quote_id": map[string]interface{}{
			"type":        "string",
			"description": "Quote ID (the `id` field from `list_quotes`, e.g. `qt_...`). Required for `get_quote_pdf`.",
		},
	}
}

func billingSchemaConditions() []map[string]interface{} {
	return []map[string]interface{}{
		{"if": ifOp("get_invoice_pdf"), "then": req("invoice_id")},
		{"if": ifOp("get_credit_memo_pdf"), "then": req("credit_memo_id")},
		{"if": ifOp("get_quote_pdf"), "then": req("quote_id")},
	}
}

// Money-unit notes attached to list envelopes so amounts are never read
// as dollars when they are cents (or vice versa).
const (
	billingMinorUnitsNote = "Amounts are integers in the currency's smallest unit (e.g. cents: 9540 = $95.40 USD)."
	billingMajorUnitsNote = "Quote amounts are in major currency units (e.g. dollars: 99 = $99.00), unlike invoices and subscriptions."
)

func billingPageParams(args map[string]interface{}) url.Values {
	params := url.Values{}
	if v, ok := optionalInt(args, "limit"); ok {
		params.Set("limit", strconv.Itoa(v))
	}
	if v, ok := optionalInt(args, "offset"); ok {
		params.Set("offset", strconv.Itoa(v))
	}
	return params
}

// withEnvelopeFields splices extra top-level keys into a formatList body,
// keeping the caller's requested density (indented for `detailed`).
func withEnvelopeFields(body string, args map[string]interface{}, defaultFormat string, extra map[string]interface{}) (string, error) {
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		return body, nil
	}
	for k, v := range extra {
		m[k] = v
	}
	return formatJSON(m, extractFormat(args, defaultFormat))
}

func handleBillingInvoices(args map[string]interface{}) (string, error) {
	page, err := listBillingAPI[BillingInvoice]("invoice", billingPageParams(args))
	if err != nil {
		return "", err
	}
	body, err := formatList(page.Data, page.Pagination, args, formatSummary, func(inv BillingInvoice) map[string]interface{} {
		return map[string]interface{}{
			"invoice_id":       inv.InvoiceID,
			"number":           inv.Number,
			"status":           inv.Status,
			"currency":         inv.Currency,
			"total_amount":     inv.TotalAmount,
			"amount_due":       inv.AmountDue,
			"amount_remaining": inv.AmountRemaining,
			"issued_at":        inv.IssuedAt,
			"line_items":       len(inv.LineItems),
		}
	})
	if err != nil {
		return "", err
	}
	return withEnvelopeFields(body, args, formatSummary, map[string]interface{}{"amount_units": billingMinorUnitsNote})
}

func handleBillingCreditMemos(args map[string]interface{}) (string, error) {
	page, err := listBillingAPI[BillingCreditMemo]("credit-memo", billingPageParams(args))
	if err != nil {
		return "", err
	}
	body, err := formatList(page.Data, page.Pagination, args, formatSummary, func(cm BillingCreditMemo) map[string]interface{} {
		return map[string]interface{}{
			"credit_memo_id": cm.CreditMemoID,
			"number":         cm.Number,
			"invoice_id":     cm.InvoiceID,
			"status":         cm.Status,
			"currency":       cm.Currency,
			"total_amount":   cm.TotalAmount,
			"created_at":     cm.CreatedAt,
			"reason":         cm.Reason,
			"line_items":     len(cm.LineItems),
		}
	})
	if err != nil {
		return "", err
	}
	return withEnvelopeFields(body, args, formatSummary, map[string]interface{}{"amount_units": billingMinorUnitsNote})
}

func handleBillingQuotes(args map[string]interface{}) (string, error) {
	page, err := listBillingAPI[BillingQuote]("quote", billingPageParams(args))
	if err != nil {
		return "", err
	}
	body, err := formatList(page.Data, page.Pagination, args, formatSummary, func(q BillingQuote) map[string]interface{} {
		out := map[string]interface{}{
			"quote_id":                       q.QuoteID,
			"number":                         q.Number,
			"status":                         q.Status,
			"currency":                       q.Currency,
			"initial_amount_total":           q.InitialAmountTotal,
			"recurring_service_amount_total": q.RecurringServiceAmountTotal,
			"recurring_interval":             q.RecurringInterval,
			"expires_at":                     q.ExpiresAt,
		}
		if q.RecurringHardwareInstallmentAmountTotal != 0 {
			out["recurring_hardware_installment_amount_total"] = q.RecurringHardwareInstallmentAmountTotal
		}
		if q.DeviceName != "" {
			out["device_name"] = q.DeviceName
		}
		if q.IsServiceChange {
			out["service_change"] = fmt.Sprintf("%s: %s -> %s", q.ServiceChangeKind, q.ServiceChangeFrom, q.ServiceChangeTo)
		}
		if q.IsReactivation {
			out["is_reactivation"] = true
		}
		return out
	})
	if err != nil {
		return "", err
	}
	return withEnvelopeFields(body, args, formatSummary, map[string]interface{}{"amount_units": billingMajorUnitsNote})
}

func handleBillingSubscriptions(args map[string]interface{}) (string, error) {
	page, err := listBillingAPI[BillingSubscription]("subscription", billingPageParams(args))
	if err != nil {
		return "", err
	}
	body, err := formatList(page.Data, page.Pagination, args, formatSummary, func(s BillingSubscription) map[string]interface{} {
		out := map[string]interface{}{
			"subscription_id":  s.SubscriptionID,
			"sku":              s.SKU,
			"status":           s.Status,
			"billing_interval": s.BillingInterval,
			"unit_amount":      s.UnitAmount,
			"currency":         s.Currency,
		}
		if s.DeviceID != "" {
			out["device_id"] = s.DeviceID
		}
		if s.CancelAt != "" {
			out["cancel_at"] = s.CancelAt
		}
		if s.FTO != nil {
			out["fto"] = fmt.Sprintf("%s %d/%d months", s.FTO.Status, s.FTO.AppliedMonths, s.FTO.RequiredMonths)
		}
		return out
	})
	if err != nil {
		return "", err
	}

	// Each subscription is one license (quantity 1); roll the page up by
	// SKU and status so "how many licenses do I have?" needs no arithmetic.
	type skuCount struct {
		SKU      string         `json:"sku"`
		Total    int64          `json:"total"`
		ByStatus map[string]int `json:"by_status"`
	}
	counts := map[string]*skuCount{}
	for _, s := range page.Data {
		c, ok := counts[s.SKU]
		if !ok {
			c = &skuCount{SKU: s.SKU, ByStatus: map[string]int{}}
			counts[s.SKU] = c
		}
		qty := s.Quantity
		if qty <= 0 {
			qty = 1
		}
		c.Total += qty
		c.ByStatus[s.Status]++
	}
	licenses := make([]*skuCount, 0, len(counts))
	for _, c := range counts {
		licenses = append(licenses, c)
	}
	sort.Slice(licenses, func(i, j int) bool { return licenses[i].SKU < licenses[j].SKU })
	scope := "this page"
	if page.Pagination.NextOffset != nil {
		scope = "this page only - more subscriptions exist; page with offset=pagination.next_offset and add the counts"
	}
	return withEnvelopeFields(body, args, formatSummary, map[string]interface{}{
		"licenses_by_sku": licenses,
		"licenses_scope":  scope,
		"amount_units":    billingMinorUnitsNote,
	})
}

// billingPDFHandler returns the handler for get_<kind>_pdf.
func billingPDFHandler(kind, idKey string) OperationHandler {
	return func(args map[string]interface{}) (string, error) {
		docID, err := requireString(args, idKey)
		if err != nil {
			return "", err
		}
		saved, err := fetchBillingPDF(kind, docID)
		if err != nil {
			return "", err
		}
		return formatSingle(map[string]interface{}{
			"document":     kind,
			idKey:          docID,
			"path":         saved.Path,
			"bytes":        saved.Bytes,
			"sha256":       saved.SHA256,
			"content_type": saved.ContentType,
			"saved_at":     time.Now().UTC().Format(time.RFC3339),
			"message":      "PDF saved on the machine running slide-mcp-server (owner-only permissions). Give the user this path; the file contents are not included in this response.",
		}, args, formatCompact)
	}
}
