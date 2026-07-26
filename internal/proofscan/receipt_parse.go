package proofscan

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ocrLine is one recognized text line from the OCR sidecar, in reading order
// (the sidecar sorts top-to-bottom, then left-to-right).
type ocrLine struct {
	Text       string  `json:"text"`
	Confidence float64 `json:"confidence"`
}

// minLineConfidence drops lines the OCR engine itself doubts. Below this,
// text is usually mangled enough to mislead the keyword heuristics.
const minLineConfidence = 0.5

// parseReceipt turns OCR lines into extracted receipt facts. It is pure
// (no I/O, no clock) and never judges — whether the facts match the bill is
// service.DeriveProofVerdict's job. Every field is best-effort except the
// caller's own rule that Amount and TransferDate gate ErrIncomplete.
func parseReceipt(all []ocrLine) *Result {
	texts := make([]string, 0, len(all))
	for _, l := range all {
		if l.Confidence < minLineConfidence {
			continue
		}
		if t := strings.TrimSpace(l.Text); t != "" {
			texts = append(texts, t)
		}
	}

	r := &Result{}
	var notes []string
	r.Amount, notes = parseAmount(texts)
	r.TransferDate = parseDate(texts)
	r.PaymentMethod, r.SenderBank = parseBankApp(texts)
	r.ReferenceNumber = parseReference(texts)
	r.SenderName = parseSender(texts)
	r.DestinationAccount = parseDestination(texts)
	r.Notes = strings.Join(notes, "; ")
	return r
}

// --- amount ---

var (
	currencyAmountRe = regexp.MustCompile(`(?i)\b(?:rp\.?|idr)\s*([0-9][0-9.,]*)`)
	bareAmountRe     = regexp.MustCompile(`\b\d{1,3}(?:\.\d{3})+(?:,\d{2})?\b|\b\d{1,3}(?:,\d{3})+(?:\.\d{2})?\b|\b\d{4,}\b`)
	amountKeywordRe  = regexp.MustCompile(`(?i)\b(?:nominal|jumlah|total|amount)\b`)
	feeLineRe        = regexp.MustCompile(`(?i)\b(?:biaya|admin|fee)\b`)
)

type amountCandidate struct {
	value    int
	raw      string
	keyword  bool
	currency bool
	fee      bool
}

func parseAmount(texts []string) (*int, []string) {
	var cands []amountCandidate
	for _, text := range texts {
		keyword := amountKeywordRe.MatchString(text)
		fee := feeLineRe.MatchString(text)

		matched := false
		for _, m := range currencyAmountRe.FindAllStringSubmatch(text, -1) {
			if v, ok := normalizeAmount(m[1]); ok {
				cands = append(cands, amountCandidate{value: v, raw: strings.TrimSpace(m[0]), keyword: keyword, currency: true, fee: fee})
				matched = true
			}
		}
		// Bare numbers are too ambiguous (dates, account numbers) to trust
		// anywhere except on a line that names an amount.
		if !matched && keyword {
			for _, m := range bareAmountRe.FindAllString(text, -1) {
				if v, ok := normalizeAmount(m); ok {
					cands = append(cands, amountCandidate{value: v, raw: m, keyword: true, fee: fee})
				}
			}
		}
	}

	// Rp 0 is never what was paid (it is the "Biaya Admin Rp0" pattern even
	// when the fee word sits on a different OCR line).
	pool := cands[:0:0]
	for _, c := range cands {
		if c.value > 0 {
			pool = append(pool, c)
		}
	}
	// Fee lines only count when nothing else was found at all.
	if nonFee := filterCandidates(pool, func(c amountCandidate) bool { return !c.fee }); len(nonFee) > 0 {
		pool = nonFee
	}
	if len(pool) == 0 {
		return nil, nil
	}

	best := pool
	if kw := filterCandidates(pool, func(c amountCandidate) bool { return c.keyword && c.currency }); len(kw) > 0 {
		best = kw
	} else if cur := filterCandidates(pool, func(c amountCandidate) bool { return c.currency }); len(cur) > 0 {
		best = cur
	}

	// Largest wins within the preferred group: receipts list fees and admin
	// charges alongside the transfer, and those are always smaller.
	chosen := best[0]
	for _, c := range best[1:] {
		if c.value > chosen.value {
			chosen = c
		}
	}

	var notes []string
	if distinctAmountValues(pool) > 1 {
		notes = append(notes, fmt.Sprintf("multiple amounts on the receipt; used %s", chosen.raw))
	}
	return &chosen.value, notes
}

func filterCandidates(cands []amountCandidate, keep func(amountCandidate) bool) []amountCandidate {
	out := cands[:0:0]
	for _, c := range cands {
		if keep(c) {
			out = append(out, c)
		}
	}
	return out
}

func distinctAmountValues(cands []amountCandidate) int {
	seen := map[int]struct{}{}
	for _, c := range cands {
		seen[c.value] = struct{}{}
	}
	return len(seen)
}

// normalizeAmount turns "2.000.000,00", "1,500,000.00" or "750.000" into
// integer rupiah.
func normalizeAmount(s string) (int, bool) {
	s = strings.TrimRight(s, ".,")
	if len(s) > 3 {
		if suffix := s[len(s)-3:]; suffix == ",00" || suffix == ".00" {
			s = s[:len(s)-3]
		}
	}
	s = strings.ReplaceAll(s, ".", "")
	s = strings.ReplaceAll(s, ",", "")
	v, err := strconv.Atoi(s)
	if err != nil || v < 0 || v > 1_000_000_000_000 {
		return 0, false
	}
	return v, true
}

// --- transfer date ---

var (
	dateKeywordRe = regexp.MustCompile(`(?i)\b(?:tanggal|tgl|waktu|date)\b`)
	isoDateRe     = regexp.MustCompile(`\b(\d{4})-(\d{1,2})-(\d{1,2})\b`)
	dmyDateRe     = regexp.MustCompile(`\b(\d{1,2})[/-](\d{1,2})[/-](\d{4})\b`)
	nameDateRe    = regexp.MustCompile(`(?i)\b(\d{1,2})\s+([a-z]+)\.?,?\s+(\d{4})\b`)
	clockRe       = regexp.MustCompile(`\b(\d{1,2})[:.](\d{2})(?:[:.](\d{2}))?\b`)
	tzTokenRe     = regexp.MustCompile(`(?i)\b(wib|wita|wit)\b`)
)

// monthsByName maps Indonesian and English month names (and common OCR-era
// abbreviations) to their number.
var monthsByName = map[string]time.Month{
	"januari": 1, "jan": 1, "january": 1,
	"februari": 2, "feb": 2, "february": 2, "pebruari": 2,
	"maret": 3, "mar": 3, "march": 3,
	"april": 4, "apr": 4,
	"mei": 5, "may": 5,
	"juni": 6, "jun": 6, "june": 6,
	"juli": 7, "jul": 7, "july": 7,
	"agustus": 8, "agu": 8, "agt": 8, "ags": 8, "aug": 8, "august": 8,
	"september": 9, "sep": 9, "sept": 9,
	"oktober": 10, "okt": 10, "oct": 10, "october": 10,
	"november": 11, "nov": 11, "nop": 11,
	"desember": 12, "des": 12, "dec": 12, "december": 12,
}

func parseDate(texts []string) *time.Time {
	// A line that labels itself as the date beats a stray date elsewhere
	// (print timestamps, promo banners).
	for _, text := range texts {
		if dateKeywordRe.MatchString(text) {
			if t := parseDateLine(text); t != nil {
				return t
			}
		}
	}
	for _, text := range texts {
		if t := parseDateLine(text); t != nil {
			return t
		}
	}
	return nil
}

func parseDateLine(text string) *time.Time {
	var year, month, day, end int
	switch {
	case isoDateRe.MatchString(text):
		m := isoDateRe.FindStringSubmatchIndex(text)
		year = atoiAt(text, m, 1)
		month = atoiAt(text, m, 2)
		day = atoiAt(text, m, 3)
		end = m[1]
	case dmyDateRe.MatchString(text):
		m := dmyDateRe.FindStringSubmatchIndex(text)
		day = atoiAt(text, m, 1)
		month = atoiAt(text, m, 2)
		year = atoiAt(text, m, 3)
		end = m[1]
	case nameDateRe.MatchString(text):
		m := nameDateRe.FindStringSubmatchIndex(text)
		day = atoiAt(text, m, 1)
		mon, ok := monthsByName[strings.ToLower(text[m[4]:m[5]])]
		if !ok {
			return nil
		}
		month = int(mon)
		year = atoiAt(text, m, 3)
		end = m[1]
	default:
		return nil
	}

	if year < 2000 || year > 2100 || month < 1 || month > 12 || day < 1 || day > 31 {
		return nil
	}

	var hour, minute, second int
	if cm := clockRe.FindStringSubmatch(text[end:]); cm != nil {
		h, _ := strconv.Atoi(cm[1])
		m, _ := strconv.Atoi(cm[2])
		if h < 24 && m < 60 {
			hour, minute = h, m
			if cm[3] != "" {
				if s, err := strconv.Atoi(cm[3]); err == nil && s < 60 {
					second = s
				}
			}
		}
	}

	// Receipts almost never carry an explicit zone; Indonesian bank apps show
	// local time. Default to WIB — treating a 23:00 WIB transfer as UTC would
	// push it hours into the future and fail the verdict's date check.
	offset := 7 * 3600
	name := "WIB"
	if tm := tzTokenRe.FindStringSubmatch(text); tm != nil {
		switch strings.ToUpper(tm[1]) {
		case "WITA":
			offset, name = 8*3600, "WITA"
		case "WIT":
			offset, name = 9*3600, "WIT"
		}
	}

	t := time.Date(year, time.Month(month), day, hour, minute, second, 0, time.FixedZone(name, offset))
	if t.Day() != day || int(t.Month()) != month {
		return nil // 31/02 and friends: time.Date silently rolls over
	}
	utc := t.UTC()
	return &utc
}

func atoiAt(text string, idx []int, group int) int {
	v, _ := strconv.Atoi(text[idx[2*group]:idx[2*group+1]])
	return v
}

// --- bank / e-wallet ---

const (
	methodBankTransfer = "bank_transfer"
	methodEWallet      = "e_wallet"
)

// bankEntries is ordered: app-specific aliases first (they pin the bank more
// precisely), wallets next, generic bank names last. DANA and OVO are matched
// case-sensitively because their lowercase forms are ordinary Indonesian words
// ("Sumber Dana" is the funding-source label, not the wallet).
var bankEntries = []struct {
	re     *regexp.Regexp
	name   string
	method string
}{
	{regexp.MustCompile(`(?i)\blivin`), "Mandiri", methodBankTransfer},
	{regexp.MustCompile(`(?i)\bbrimo\b`), "BRI", methodBankTransfer},
	{regexp.MustCompile(`(?i)\bm-?bca\b|\bmybca\b|\bklikbca\b`), "BCA", methodBankTransfer},
	{regexp.MustCompile(`(?i)\bwondr\b`), "BNI", methodBankTransfer},
	{regexp.MustCompile(`(?i)\bgo-?pay\b`), "GoPay", methodEWallet},
	{regexp.MustCompile(`(?i)\bshopee\s*pay\b`), "ShopeePay", methodEWallet},
	{regexp.MustCompile(`(?i)\blink\s*aja\b`), "LinkAja", methodEWallet},
	{regexp.MustCompile(`\bDANA\b`), "DANA", methodEWallet},
	{regexp.MustCompile(`\bOVO\b`), "OVO", methodEWallet},
	{regexp.MustCompile(`(?i)\bbca\b`), "BCA", methodBankTransfer},
	{regexp.MustCompile(`(?i)\bbri\b`), "BRI", methodBankTransfer},
	{regexp.MustCompile(`(?i)\bbni\b`), "BNI", methodBankTransfer},
	{regexp.MustCompile(`(?i)\bmandiri\b`), "Mandiri", methodBankTransfer},
	{regexp.MustCompile(`(?i)\bcimb\b`), "CIMB Niaga", methodBankTransfer},
	{regexp.MustCompile(`(?i)\bpermata\b`), "Permata", methodBankTransfer},
	{regexp.MustCompile(`(?i)\bbsi\b`), "BSI", methodBankTransfer},
	{regexp.MustCompile(`(?i)\bbtn\b`), "BTN", methodBankTransfer},
	{regexp.MustCompile(`(?i)\bdanamon\b`), "Danamon", methodBankTransfer},
	{regexp.MustCompile(`(?i)\bbank\s+jago\b|\bjago\b`), "Jago", methodBankTransfer},
	{regexp.MustCompile(`(?i)\bseabank\b`), "SeaBank", methodBankTransfer},
	{regexp.MustCompile(`(?i)\bjenius\b`), "Jenius", methodBankTransfer},
}

// parseBankApp identifies the app the screenshot came from — receipts are
// screenshots of the sender's own app, so the first branding hit names the
// sender's bank or wallet.
func parseBankApp(texts []string) (method, bank *string) {
	for _, text := range texts {
		for _, e := range bankEntries {
			if e.re.MatchString(text) {
				m, b := e.method, e.name
				return &m, &b
			}
		}
	}
	return nil, nil
}

// --- reference number ---

var (
	refKeywordRe = regexp.MustCompile(`(?i)(?:\bno\.?\s*ref(?:erensi)?\b\.?|\bref(?:erensi|erence)?\s*(?:no|number)\b\.?|\bref(?:erensi|erence)?\s*:|\bid\s*transaksi\b|\bno\.?\s*transaksi\b|\btransaction\s*id\b)`)
	refTokenRe   = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9-]{5,}`)
)

func parseReference(texts []string) *string {
	for i, text := range texts {
		loc := refKeywordRe.FindStringIndex(text)
		if loc == nil {
			continue
		}
		if tok := refToken(text[loc[1]:]); tok != nil {
			return tok
		}
		// Some apps put the label and the value on separate lines.
		if i+1 < len(texts) {
			if tok := refToken(texts[i+1]); tok != nil {
				return tok
			}
		}
	}
	return nil
}

// refToken returns the first plausible reference token: long enough and
// containing at least one digit, so label words never qualify.
func refToken(s string) *string {
	for _, tok := range refTokenRe.FindAllString(s, -1) {
		if strings.ContainsAny(tok, "0123456789") {
			return &tok
		}
	}
	return nil
}

// --- sender name ---

var (
	senderKeywordRe = regexp.MustCompile(`(?i)(?:\bdari\b|\bpengirim\b|\bsumber\s+dana\b|\bfrom\b)`)
	maskedRunRe     = regexp.MustCompile(`[*•xX]{2,}[\s-]?\d*|\b\d{4,}\b`)
	letterRe        = regexp.MustCompile(`[A-Za-z]`)
)

func parseSender(texts []string) *string {
	for i, text := range texts {
		loc := senderKeywordRe.FindStringIndex(text)
		if loc == nil {
			continue
		}
		if name := senderName(text[loc[1]:]); name != nil {
			return name
		}
		if i+1 < len(texts) {
			if name := senderName(texts[i+1]); name != nil {
				return name
			}
		}
	}
	return nil
}

// senderName cleans a candidate value: account masks and digit runs go, and
// what remains must still look like a name.
func senderName(s string) *string {
	s = maskedRunRe.ReplaceAllString(s, " ")
	s = strings.Trim(strings.Join(strings.Fields(s), " "), ":;,.-— ")
	if len(letterRe.FindAllString(s, -1)) < 3 {
		return nil
	}
	return &s
}

// --- destination account ---

var (
	destKeywordRe = regexp.MustCompile(`(?i)(?:\bke\b|\btujuan\b|\bpenerima\b|\brekening\s+tujuan\b|\bno\.?\s*rekening\b)`)
	destValueRe   = regexp.MustCompile(`[*•xX]{2,}[\s-]?\d{2,}|\b\d{6,}\b|\b\d{4,}[*•xX]{2,}\d*`)
)

// parseDestination finds an account-number-looking run near a destination
// label. Set only when reasonably confident: the verdict never evaluates it,
// it only surfaces it to the owner as unchecked.
func parseDestination(texts []string) *string {
	for i, text := range texts {
		loc := destKeywordRe.FindStringIndex(text)
		if loc == nil {
			continue
		}
		// The value is usually on the label line or within the next two.
		if v := destValueRe.FindString(text[loc[1]:]); v != "" {
			return &v
		}
		for j := i + 1; j <= i+2 && j < len(texts); j++ {
			if v := destValueRe.FindString(texts[j]); v != "" {
				return &v
			}
		}
	}
	return nil
}
