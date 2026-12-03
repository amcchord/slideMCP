package main

// Billing wrappers (Slide API v1.53.0, tag "Billing"). Every endpoint is a
// read and needs the scoped-token permission `billing:read`.
//
// Money: invoices, credit memos and subscriptions use the currency's
// smallest unit (cents for USD); quotes use major units (dollars).
//
// PDF endpoints return application/pdf bytes. They are saved to a private
// local directory and only the path + checksum is returned to the model:
// the bytes never go into tool output and are never uploaded anywhere.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const permBillingRead = "billing:read"

type BillingInvoiceLineItem struct {
	Description        string   `json:"description"`
	SKU                string   `json:"sku,omitempty"`
	Quantity           *int64   `json:"quantity,omitempty"`
	UnitAmount         *int64   `json:"unit_amount,omitempty"`
	SubtotalAmount     int64    `json:"subtotal_amount"`
	DiscountAmount     int64    `json:"discount_amount"`
	TaxAmount          int64    `json:"tax_amount"`
	TotalAmount        int64    `json:"total_amount"`
	Proration          bool     `json:"proration"`
	ServicePeriodStart string   `json:"service_period_start,omitempty"`
	ServicePeriodEnd   string   `json:"service_period_end,omitempty"`
	DeviceIDs          []string `json:"device_ids"`
}

type BillingInvoice struct {
	InvoiceID       string                   `json:"invoice_id"`
	Number          string                   `json:"number"`
	Status          string                   `json:"status"`
	Currency        string                   `json:"currency"`
	SubtotalAmount  int64                    `json:"subtotal_amount"`
	DiscountAmount  int64                    `json:"discount_amount"`
	TaxAmount       int64                    `json:"tax_amount"`
	TotalAmount     int64                    `json:"total_amount"`
	AmountDue       int64                    `json:"amount_due"`
	AmountPaid      int64                    `json:"amount_paid"`
	AmountRemaining int64                    `json:"amount_remaining"`
	CreatedAt       string                   `json:"created_at"`
	IssuedAt        string                   `json:"issued_at"`
	LineItems       []BillingInvoiceLineItem `json:"line_items"`
	CreditMemoIDs   []string                 `json:"credit_memo_ids"`
}

type BillingCreditMemoLineItem struct {
	Description    string   `json:"description"`
	SKU            string   `json:"sku,omitempty"`
	Quantity       int64    `json:"quantity"`
	UnitAmount     *int64   `json:"unit_amount,omitempty"`
	SubtotalAmount int64    `json:"subtotal_amount"`
	DiscountAmount int64    `json:"discount_amount"`
	TaxAmount      int64    `json:"tax_amount"`
	TotalAmount    int64    `json:"total_amount"`
	DeviceIDs      []string `json:"device_ids"`
}

type BillingCreditMemo struct {
	CreditMemoID   string                      `json:"credit_memo_id"`
	InvoiceID      string                      `json:"invoice_id"`
	Number         string                      `json:"number"`
	Status         string                      `json:"status"`
	Reason         string                      `json:"reason,omitempty"`
	Currency       string                      `json:"currency"`
	SubtotalAmount int64                       `json:"subtotal_amount"`
	DiscountAmount int64                       `json:"discount_amount"`
	TaxAmount      int64                       `json:"tax_amount"`
	TotalAmount    int64                       `json:"total_amount"`
	CreatedAt      string                      `json:"created_at"`
	EffectiveAt    string                      `json:"effective_at,omitempty"`
	VoidedAt       string                      `json:"voided_at,omitempty"`
	LineItems      []BillingCreditMemoLineItem `json:"line_items"`
}

type BillingQuote struct {
	QuoteID                                 string   `json:"id"`
	Number                                  string   `json:"number"`
	Status                                  string   `json:"status"`
	AccountID                               string   `json:"account_id"`
	Currency                                string   `json:"currency"`
	InitialAmountTotal                      float64  `json:"initial_amount_total"`
	RecurringHardwareInstallmentAmountTotal float64  `json:"recurring_hardware_installment_amount_total"`
	RecurringServiceAmountTotal             float64  `json:"recurring_service_amount_total"`
	CurrentRecurringServiceAmount           *float64 `json:"current_recurring_service_amount,omitempty"`
	RecurringInterval                       string   `json:"recurring_interval,omitempty"`
	Created                                 string   `json:"created"`
	ExpiresAt                               string   `json:"expires_at"`
	PDFDownloadURL                          string   `json:"pdf_download_url"`
	PONumber                                string   `json:"po_number,omitempty"`
	ShippingOption                          string   `json:"shipping_option"`
	ShippingDate                            string   `json:"shipping_date,omitempty"`
	IsServiceChange                         bool     `json:"is_service_change"`
	IsReactivation                          bool     `json:"is_reactivation"`
	ServiceChangeKind                       string   `json:"service_change_kind,omitempty"`
	ServiceChangeFrom                       string   `json:"service_change_from,omitempty"`
	ServiceChangeTo                         string   `json:"service_change_to,omitempty"`
	DeviceName                              string   `json:"device_name,omitempty"`
	SerialNumber                            string   `json:"serial_number,omitempty"`
}

type BillingSubscriptionFTO struct {
	Status         string `json:"status"`
	AppliedMonths  int    `json:"applied_months"`
	RequiredMonths int    `json:"required_months"`
}

type BillingSubscription struct {
	SubscriptionID        string                  `json:"subscription_id"`
	SKU                   string                  `json:"sku"`
	Status                string                  `json:"status"`
	Quantity              int64                   `json:"quantity"`
	UnitAmount            int64                   `json:"unit_amount"`
	Currency              string                  `json:"currency"`
	BillingInterval       string                  `json:"billing_interval"`
	UsageBilled           bool                    `json:"usage_billed"`
	DeviceID              string                  `json:"device_id,omitempty"`
	PurchasedAt           string                  `json:"purchased_at,omitempty"`
	ActivatedAt           string                  `json:"activated_at,omitempty"`
	ScheduledActivationAt string                  `json:"scheduled_activation_at,omitempty"`
	CancelAt              string                  `json:"cancel_at,omitempty"`
	FTO                   *BillingSubscriptionFTO `json:"fto,omitempty"`
}

// listBillingAPI calls one of the paginated GET /v1/billing/* list endpoints.
func listBillingAPI[T any](resource string, params url.Values) (*PaginatedResponse[T], error) {
	endpoint := "/v1/billing/" + resource
	if len(params) > 0 {
		endpoint += "?" + params.Encode()
	}
	data, err := makeAPIRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, withTokenPermissionHint(err, permBillingRead)
	}
	var out PaginatedResponse[T]
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("failed to parse billing %s response: %w", resource, err)
	}
	return &out, nil
}

// billingDocIDPattern bounds document IDs (in_..., cn_..., qt_...) before
// they are used in a URL path or a local filename.
var billingDocIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// billingPDFKinds maps the tool-facing document kind to its API resource.
var billingPDFKinds = map[string]string{
	"invoice":     "invoice",
	"credit_memo": "credit-memo",
	"quote":       "quote",
}

// SavedDownload describes a file written by saveLocalDownload.
type SavedDownload struct {
	Path        string `json:"path"`
	Bytes       int    `json:"bytes"`
	SHA256      string `json:"sha256"`
	ContentType string `json:"content_type"`
}

// fetchBillingPDF downloads GET /v1/billing/{resource}/{id}/pdf through the
// shared auth/retry path and saves it locally.
func fetchBillingPDF(kind, docID string) (*SavedDownload, error) {
	resource, ok := billingPDFKinds[kind]
	if !ok {
		return nil, fmt.Errorf("unknown billing document kind %q", kind)
	}
	if !billingDocIDPattern.MatchString(docID) {
		return nil, fmt.Errorf("invalid %s id %q: expected letters, digits, '_' or '-'", kind, docID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), apiOperationTimeout)
	defer cancel()
	endpoint := "/v1/billing/" + resource + "/" + url.PathEscape(docID) + "/pdf"
	data, contentType, err := makeAPIRequestAcceptContext(ctx, http.MethodGet, endpoint, nil, "application/pdf, application/json;q=0.5")
	if err != nil {
		return nil, withTokenPermissionHint(err, permBillingRead)
	}
	isPDF := strings.HasPrefix(strings.ToLower(strings.TrimSpace(contentType)), "application/pdf") ||
		bytes.HasPrefix(data, []byte("%PDF-"))
	if !isPDF {
		return nil, fmt.Errorf("Slide API %s returned %q (%d bytes), not a PDF; nothing was saved", endpoint, contentType, len(data))
	}
	if contentType == "" {
		contentType = "application/pdf"
	}
	return saveLocalDownload(kind+"-"+docID+".pdf", data, contentType)
}

// downloadDirEnv overrides where downloaded documents are written.
const downloadDirEnv = "SLIDE_DOWNLOAD_DIR"

// localDownloadDir returns $SLIDE_DOWNLOAD_DIR, or
// <user cache dir>/slide-mcp-server/downloads, as an absolute path.
func localDownloadDir() (string, error) {
	if dir := strings.TrimSpace(os.Getenv(downloadDirEnv)); dir != "" {
		return filepath.Abs(dir)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine a download directory (set %s): %w", downloadDirEnv, err)
	}
	return filepath.Abs(filepath.Join(cache, ServerName, "downloads"))
}

// saveLocalDownload atomically writes data to <download dir>/<filename>
// with owner-only permissions (dir 0700, file 0600). filename must be a
// bare name; callers build it from validated IDs.
func saveLocalDownload(filename string, data []byte, contentType string) (*SavedDownload, error) {
	if filename == "" || filename != filepath.Base(filename) || strings.ContainsAny(filename, `/\`) {
		return nil, fmt.Errorf("invalid download filename %q", filename)
	}
	dir, err := localDownloadDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create download directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".slide-download-*")
	if err != nil {
		return nil, fmt.Errorf("create download file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		cleanup()
		return nil, fmt.Errorf("write download file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return nil, fmt.Errorf("close download file: %w", err)
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		cleanup()
		return nil, fmt.Errorf("set download file permissions: %w", err)
	}
	final := filepath.Join(dir, filename)
	if err := os.Rename(tmpName, final); err != nil {
		cleanup()
		return nil, fmt.Errorf("save download file: %w", err)
	}
	sum := sha256.Sum256(data)
	return &SavedDownload{
		Path:        final,
		Bytes:       len(data),
		SHA256:      hex.EncodeToString(sum[:]),
		ContentType: contentType,
	}, nil
}
