package proofscan

import (
	"testing"
	"time"
)

func intPtr(v int) *int              { return &v }
func timePtr(v time.Time) *time.Time { return &v }
func strPtr(v string) *string        { return &v }

// lines builds high-confidence OCR lines from plain strings, mirroring what the
// sidecar returns for a clean screenshot.
func lines(texts ...string) []ocrLine {
	out := make([]ocrLine, len(texts))
	for i, t := range texts {
		out[i] = ocrLine{Text: t, Confidence: 0.95}
	}
	return out
}

func TestParseReceipt_Receipts(t *testing.T) {
	tests := map[string]struct {
		lines []ocrLine
		want  Result
	}{
		"BCA m-Transfer": {
			lines: lines(
				"m-BCA",
				"m-Transfer BERHASIL",
				"08/07/2026 10:12:45",
				"Ke 1234567890",
				"BUDI SANTOSO",
				"Rp 2.000.000,00",
				"No. Ref 95123ABC456",
			),
			want: Result{
				Amount:             intPtr(2000000),
				TransferDate:       timePtr(time.Date(2026, 7, 8, 3, 12, 45, 0, time.UTC)), // 10:12:45 WIB
				PaymentMethod:      strPtr("bank_transfer"),
				SenderBank:         strPtr("BCA"),
				DestinationAccount: strPtr("1234567890"),
				ReferenceNumber:    strPtr("95123ABC456"),
			},
		},
		"Mandiri Livin with admin fee line": {
			lines: lines(
				"Livin' by Mandiri",
				"Transfer Berhasil",
				"08 Jul 2026 10:12 WIB",
				"Penerima",
				"BUDI SANTOSO",
				"Bank Mandiri ****7890",
				"Nominal",
				"Rp2.000.000",
				"Biaya Admin",
				"Rp0",
				"No. Referensi 202607081234567",
			),
			want: Result{
				Amount:             intPtr(2000000), // largest wins; the Rp0 fee must not
				TransferDate:       timePtr(time.Date(2026, 7, 8, 3, 12, 0, 0, time.UTC)),
				PaymentMethod:      strPtr("bank_transfer"),
				SenderBank:         strPtr("Mandiri"),
				DestinationAccount: strPtr("****7890"),
				ReferenceNumber:    strPtr("202607081234567"),
			},
		},
		"BRImo": {
			lines: lines(
				"BRImo",
				"Transfer Berhasil",
				"01-07-2026 08:00:00 WIB",
				"Nominal Rp1.000.000",
				"No. Ref: 706123456789",
			),
			want: Result{
				Amount:          intPtr(1000000),
				TransferDate:    timePtr(time.Date(2026, 7, 1, 1, 0, 0, 0, time.UTC)),
				PaymentMethod:   strPtr("bank_transfer"),
				SenderBank:      strPtr("BRI"),
				ReferenceNumber: strPtr("706123456789"),
			},
		},
		"GoPay total includes fee": {
			lines: lines(
				"gopay",
				"Pembayaran Berhasil",
				"25 Juli 2026, 14:30 WIB",
				"Total Rp2.002.500",
				"Dari: ANDI WIJAYA",
				"ID Transaksi GP-123456789",
			),
			want: Result{
				// The keyword line is what the receipt claims was paid; whether it
				// matches the bill is the verdict's business, not the parser's.
				Amount:          intPtr(2002500),
				TransferDate:    timePtr(time.Date(2026, 7, 25, 7, 30, 0, 0, time.UTC)),
				PaymentMethod:   strPtr("e_wallet"),
				SenderBank:      strPtr("GoPay"),
				SenderName:      strPtr("ANDI WIJAYA"),
				ReferenceNumber: strPtr("GP-123456789"),
			},
		},
		"DANA date only assumes WIB midnight": {
			lines: lines(
				"DANA",
				"Pembayaran Berhasil",
				"10/07/2026",
				"Jumlah",
				"Rp 1.500.000",
			),
			want: Result{
				Amount:        intPtr(1500000),
				TransferDate:  timePtr(time.Date(2026, 7, 9, 17, 0, 0, 0, time.UTC)), // 00:00 WIB
				PaymentMethod: strPtr("e_wallet"),
				SenderBank:    strPtr("DANA"),
			},
		},
		"OVO indonesian month name": {
			lines: lines(
				"OVO",
				"Transfer Berhasil",
				"8 Agustus 2026 20:15",
				"Nominal Transfer Rp750.000",
			),
			want: Result{
				Amount:        intPtr(750000),
				TransferDate:  timePtr(time.Date(2026, 8, 8, 13, 15, 0, 0, time.UTC)),
				PaymentMethod: strPtr("e_wallet"),
				SenderBank:    strPtr("OVO"),
			},
		},
		"english IDR format": {
			lines: lines("Payment successful", "IDR 1,500,000.00", "12 May 2026 09:30"),
			want: Result{
				Amount:       intPtr(1500000),
				TransferDate: timePtr(time.Date(2026, 5, 12, 2, 30, 0, 0, time.UTC)),
			},
		},
		"amount without date": {
			lines: lines("Transfer", "Rp 2.000.000"),
			want:  Result{Amount: intPtr(2000000)},
		},
		"garbage yields nothing": {
			lines: lines("lorem ipsum", "dolor sit amet"),
			want:  Result{},
		},
		"reference on next line": {
			lines: lines("No. Ref", "ABC123456", "Rp 500.000", "01/07/2026"),
			want: Result{
				Amount:          intPtr(500000),
				TransferDate:    timePtr(time.Date(2026, 6, 30, 17, 0, 0, 0, time.UTC)),
				ReferenceNumber: strPtr("ABC123456"),
			},
		},
		"labelled date preferred over stray date": {
			lines: lines("Cetak 01/01/2020", "Tanggal 05/07/2026", "Rp 100.000"),
			want: Result{
				Amount:       intPtr(100000),
				TransferDate: timePtr(time.Date(2026, 7, 4, 17, 0, 0, 0, time.UTC)),
			},
		},
		// Verbatim PaddleOCR output for a BCA-style screenshot: labels and
		// values are separate lines because they sit in separate columns.
		"real OCR output with label and value columns": {
			lines: lines(
				"m-BCA",
				"m-Transfer BERHASIL",
				"Tanggal",
				"08/07/2026 10:12:45 WIB",
				"Ke",
				"1234567890",
				"BUDI SANTOSO",
				"Jumlah",
				"Rp 2.000.000,00",
				"Berita",
				"Sewa kamar Juli",
				"No. Ref",
				"95123ABC456",
			),
			want: Result{
				Amount:             intPtr(2000000),
				TransferDate:       timePtr(time.Date(2026, 7, 8, 3, 12, 45, 0, time.UTC)),
				PaymentMethod:      strPtr("bank_transfer"),
				SenderBank:         strPtr("BCA"),
				DestinationAccount: strPtr("1234567890"),
				ReferenceNumber:    strPtr("95123ABC456"),
			},
		},
		"sumber dana is not the DANA wallet": {
			lines: lines("Sumber Dana", "BUDI SANTOSO", "Rp 300.000"),
			want: Result{
				Amount:     intPtr(300000),
				SenderName: strPtr("BUDI SANTOSO"),
			},
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			got := parseReceipt(tc.lines)
			assertIntPtr(t, "Amount", got.Amount, tc.want.Amount)
			assertTimePtr(t, "TransferDate", got.TransferDate, tc.want.TransferDate)
			assertStrPtr(t, "PaymentMethod", got.PaymentMethod, tc.want.PaymentMethod)
			assertStrPtr(t, "SenderName", got.SenderName, tc.want.SenderName)
			assertStrPtr(t, "SenderBank", got.SenderBank, tc.want.SenderBank)
			assertStrPtr(t, "DestinationAccount", got.DestinationAccount, tc.want.DestinationAccount)
			assertStrPtr(t, "ReferenceNumber", got.ReferenceNumber, tc.want.ReferenceNumber)
		})
	}
}

func TestParseReceipt_MultipleAmountsNoted(t *testing.T) {
	got := parseReceipt(lines("Rp 2.000.000", "Rp 50.000"))
	if got.Amount == nil || *got.Amount != 2000000 {
		t.Fatalf("want largest amount 2000000, got %v", got.Amount)
	}
	if got.Notes == "" {
		t.Fatalf("want a note about multiple amounts, got empty notes")
	}
}

func TestParseReceipt_CleanReceiptHasNoNotes(t *testing.T) {
	got := parseReceipt(lines("Nominal Rp1.000.000", "01/07/2026"))
	if got.Notes != "" {
		t.Fatalf("want empty notes on a clean receipt, got %q", got.Notes)
	}
}

func TestParseReceipt_LowConfidenceLinesIgnored(t *testing.T) {
	got := parseReceipt([]ocrLine{
		{Text: "Rp 9.999.999", Confidence: 0.2},
		{Text: "Rp 1.000.000", Confidence: 0.9},
	})
	if got.Amount == nil || *got.Amount != 1000000 {
		t.Fatalf("low-confidence line should be ignored, got %v", got.Amount)
	}
}

func assertIntPtr(t *testing.T, field string, got, want *int) {
	t.Helper()
	switch {
	case want == nil && got != nil:
		t.Errorf("%s: want nil, got %d", field, *got)
	case want != nil && got == nil:
		t.Errorf("%s: want %d, got nil", field, *want)
	case want != nil && *got != *want:
		t.Errorf("%s: want %d, got %d", field, *want, *got)
	}
}

func assertStrPtr(t *testing.T, field string, got, want *string) {
	t.Helper()
	switch {
	case want == nil && got != nil:
		t.Errorf("%s: want nil, got %q", field, *got)
	case want != nil && got == nil:
		t.Errorf("%s: want %q, got nil", field, *want)
	case want != nil && *got != *want:
		t.Errorf("%s: want %q, got %q", field, *want, *got)
	}
}

func assertTimePtr(t *testing.T, field string, got, want *time.Time) {
	t.Helper()
	switch {
	case want == nil && got != nil:
		t.Errorf("%s: want nil, got %s", field, got)
	case want != nil && got == nil:
		t.Errorf("%s: want %s, got nil", field, want)
	case want != nil && !got.Equal(*want):
		t.Errorf("%s: want %s, got %s", field, want, got)
	}
}
