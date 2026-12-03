package sales_test

import (
	"testing"

	"gyomu/app/internal/sales"
)

func TestLineAmount(t *testing.T) {
	tests := []struct {
		name      string
		unitPrice int64
		qtyMilli  int64
		want      int64
	}{
		{"1個", 1000, 1000, 1000},
		{"3個", 1200, 3000, 3600},
		{"1.5個", 1000, 1500, 1500},
		{"0.5時間×3000円", 3000, 500, 1500},
		{"端数は四捨五入（切り上げ側）", 333, 1500, 500}, // 499.5 → 500
		{"端数は四捨五入（切り捨て側）", 333, 1400, 466}, // 466.2 → 466
		{"数量ゼロ", 1000, 0, 0},
		{"単価ゼロ", 0, 5000, 0},
		{"小数数量 1.234", 10000, 1234, 12340},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := sales.LineAmount(tc.unitPrice, tc.qtyMilli)
			if got != tc.want {
				t.Errorf("金額が想定と異なります: got=%d want=%d", got, tc.want)
			}
		})
	}
}

// 税率ごとにまとめてから計算すること。
//
// 明細ごとに税を計算して足すと、端数の積み重ねで請求額がずれる。
func TestComputeGroupsByTaxRate(t *testing.T) {
	// 105 円の明細が 3 行。10% だと 1 行ずつでは 10.5 → 10（切り捨て）で 30 円。
	// まとめると 315 × 10% = 31.5 → 31 円。
	lines := []sales.Line{
		{TaxRate: 10, Amount: 105},
		{TaxRate: 10, Amount: 105},
		{TaxRate: 10, Amount: 105},
	}
	got := sales.Compute(lines, 0, sales.RoundFloor)

	if got.Subtotal != 315 {
		t.Errorf("小計が想定と異なります: %d", got.Subtotal)
	}
	if got.TaxTotal != 31 {
		t.Errorf("税額が想定と異なります: got=%d want=31（明細ごとに計算すると 30 になる）", got.TaxTotal)
	}
	if got.Total != 346 {
		t.Errorf("合計が想定と異なります: %d", got.Total)
	}
}

// 複数税率が混在する場合、税率ごとの内訳が出ること（適格請求書の要件）。
func TestComputeMixedTaxRates(t *testing.T) {
	lines := []sales.Line{
		{TaxRate: 10, Amount: 10000}, // 標準税率
		{TaxRate: 8, Amount: 5000},   // 軽減税率
		{TaxRate: 0, Amount: 2000},   // 非課税
	}
	got := sales.Compute(lines, 0, sales.RoundFloor)

	if got.Subtotal != 17000 {
		t.Errorf("小計が想定と異なります: %d", got.Subtotal)
	}
	if len(got.Rows) != 3 {
		t.Fatalf("税率の内訳が 3 行ではありません: %d", len(got.Rows))
	}

	byRate := map[int]sales.TaxRow{}
	for _, r := range got.Rows {
		byRate[r.TaxRate] = r
	}
	if byRate[10].Tax != 1000 {
		t.Errorf("10%% の税額が想定と異なります: %d", byRate[10].Tax)
	}
	if byRate[8].Tax != 400 {
		t.Errorf("8%% の税額が想定と異なります: %d", byRate[8].Tax)
	}
	if byRate[0].Tax != 0 {
		t.Errorf("非課税に税額が付いています: %d", byRate[0].Tax)
	}
	if got.TaxTotal != 1400 {
		t.Errorf("税額合計が想定と異なります: %d", got.TaxTotal)
	}
	if got.Total != 18400 {
		t.Errorf("合計が想定と異なります: %d", got.Total)
	}

	// 税率の高い順に並ぶこと
	if got.Rows[0].TaxRate != 10 || got.Rows[2].TaxRate != 0 {
		t.Errorf("税率の並び順が想定と異なります: %+v", got.Rows)
	}
}

// 端数処理の設定が効くこと。
func TestComputeRounding(t *testing.T) {
	// 1005 円 × 10% = 100.5
	lines := []sales.Line{{TaxRate: 10, Amount: 1005}}

	tests := []struct {
		mode string
		want int64
	}{
		{sales.RoundFloor, 100},
		{sales.RoundCeil, 101},
		{sales.RoundHalf, 101},
	}
	for _, tc := range tests {
		t.Run(tc.mode, func(t *testing.T) {
			got := sales.Compute(lines, 0, tc.mode)
			if got.TaxTotal != tc.want {
				t.Errorf("税額が想定と異なります: got=%d want=%d", got.TaxTotal, tc.want)
			}
		})
	}
}

// 値引きは税率ごとに按分し、合計が必ず一致すること。
func TestComputeDiscountAllocation(t *testing.T) {
	lines := []sales.Line{
		{TaxRate: 10, Amount: 7000},
		{TaxRate: 8, Amount: 3000},
	}
	// 1000 円の値引き → 10% へ 700、8% へ 300
	got := sales.Compute(lines, 1000, sales.RoundFloor)

	if got.Discount != 1000 {
		t.Errorf("値引き額が想定と異なります: %d", got.Discount)
	}

	var taxableSum int64
	for _, r := range got.Rows {
		taxableSum += r.Taxable
	}
	if taxableSum != 9000 {
		t.Errorf("按分後の課税対象の合計が合いません: got=%d want=9000", taxableSum)
	}

	byRate := map[int]sales.TaxRow{}
	for _, r := range got.Rows {
		byRate[r.TaxRate] = r
	}
	if byRate[10].Taxable != 6300 {
		t.Errorf("10%% の課税対象が想定と異なります: %d", byRate[10].Taxable)
	}
	if byRate[8].Taxable != 2700 {
		t.Errorf("8%% の課税対象が想定と異なります: %d", byRate[8].Taxable)
	}
}

// 按分で端数が出ても、値引きの合計が必ず一致すること。
func TestComputeDiscountRemainderIsExact(t *testing.T) {
	lines := []sales.Line{
		{TaxRate: 10, Amount: 3333},
		{TaxRate: 8, Amount: 3333},
		{TaxRate: 0, Amount: 3334},
	}
	const discount = 1000
	got := sales.Compute(lines, discount, sales.RoundFloor)

	var taxableSum int64
	for _, r := range got.Rows {
		taxableSum += r.Taxable
	}
	if taxableSum != got.Subtotal-discount {
		t.Errorf("按分の端数で合計がずれています: 課税対象合計=%d 小計-値引き=%d",
			taxableSum, got.Subtotal-discount)
	}
}

// 値引きが小計を超えても破綻しないこと。
func TestComputeDiscountCapped(t *testing.T) {
	lines := []sales.Line{{TaxRate: 10, Amount: 1000}}
	got := sales.Compute(lines, 99999, sales.RoundFloor)

	if got.Discount != 1000 {
		t.Errorf("値引きが小計に制限されていません: %d", got.Discount)
	}
	if got.Total != 0 {
		t.Errorf("合計が 0 になっていません: %d", got.Total)
	}
	for _, r := range got.Rows {
		if r.Taxable < 0 || r.Tax < 0 {
			t.Errorf("負の課税対象・税額が出ています: %+v", r)
		}
	}
}

// 値引きの行だけの税率（納品の最後の回など）は、マイナスのまま税額も差し引くこと。
func TestComputeNegativeRateLine(t *testing.T) {
	got := sales.Compute([]sales.Line{{TaxRate: 10, Amount: 1000}, {TaxRate: 8, Amount: -43}}, 0, sales.RoundFloor)
	if len(got.Rows) != 2 {
		t.Fatalf("税率ごとの内訳が 2 行ではありません: %+v", got.Rows)
	}
	for _, r := range got.Rows {
		switch r.TaxRate {
		case 10:
			if r.Taxable != 1000 || r.Tax != 100 {
				t.Errorf("10%% の内訳: %+v", r)
			}
		case 8:
			// -43 × 8% = -3.44 → 切り捨て（0 に向けて）で -3
			if r.Taxable != -43 || r.Tax != -3 {
				t.Errorf("8%% の内訳: %+v", r)
			}
		}
	}
	if got.Subtotal != 957 || got.TaxTotal != 97 || got.Total != 1054 {
		t.Errorf("合計が想定と異なります: %+v", got)
	}
}

func TestComputeEmpty(t *testing.T) {
	got := sales.Compute(nil, 0, sales.RoundFloor)
	if got.Subtotal != 0 || got.Total != 0 || got.TaxTotal != 0 {
		t.Errorf("空の明細で 0 になりません: %+v", got)
	}
	if got.Rows == nil {
		t.Error("税率の内訳が null です（空配列を返してください）")
	}
}

func TestFormatQuantity(t *testing.T) {
	tests := []struct {
		milli int64
		want  string
	}{
		{1000, "1"},
		{1500, "1.5"},
		{1234, "1.234"},
		{100, "0.1"},
		{0, "0"},
		{10000, "10"},
		{-1500, "-1.5"},
		{1050, "1.05"},
	}
	for _, tc := range tests {
		if got := sales.FormatQuantity(tc.milli); got != tc.want {
			t.Errorf("%d → got=%q want=%q", tc.milli, got, tc.want)
		}
	}
}

func TestParseQuantity(t *testing.T) {
	tests := []struct {
		in   string
		want int64
	}{
		{"1", 1000},
		{"1.5", 1500},
		{"0.5", 500},
		{"1.234", 1234},
		{"", 0},
		{" 2 ", 2000},
		{"1０", 0}, // 全角数字は受け付けない（誤入力として弾く）
	}
	for _, tc := range tests {
		got, err := sales.ParseQuantity(tc.in)
		if tc.in == "1０" {
			if err == nil {
				t.Errorf("全角数字が受け入れられました: %q", tc.in)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q の解釈に失敗しました: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%q → got=%d want=%d", tc.in, got, tc.want)
		}
	}
}

// 数量の表示と入力が往復すること。
func TestQuantityRoundTrip(t *testing.T) {
	for _, milli := range []int64{0, 1, 100, 1000, 1500, 1234, 999999} {
		s := sales.FormatQuantity(milli)
		got, err := sales.ParseQuantity(s)
		if err != nil {
			t.Fatalf("%d → %q の解釈に失敗: %v", milli, s, err)
		}
		if got != milli {
			t.Errorf("往復で値が変わりました: %d → %q → %d", milli, s, got)
		}
	}
}

func TestParseMoney(t *testing.T) {
	tests := []struct {
		in   string
		want int64
	}{
		{"1000", 1000},
		{"1,000", 1000},
		{"1000円", 1000},
		{"￥1,234", 1234},
		{"", 0},
		{"-500", -500},
	}
	for _, tc := range tests {
		got, err := sales.ParseMoney(tc.in)
		if err != nil {
			t.Errorf("%q の解釈に失敗しました: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%q → got=%d want=%d", tc.in, got, tc.want)
		}
	}

	if _, err := sales.ParseMoney("abc"); err == nil {
		t.Error("文字列が金額として受け入れられました")
	}
}

func TestFormatYen(t *testing.T) {
	tests := []struct {
		in   int64
		want string
	}{
		{0, "0円"},
		{100, "100円"},
		{1000, "1,000円"},
		{1234567, "1,234,567円"},
		{-1500, "-1,500円"},
	}
	for _, tc := range tests {
		if got := sales.FormatYen(tc.in); got != tc.want {
			t.Errorf("%d → got=%q want=%q", tc.in, got, tc.want)
		}
	}
}

func TestValidTaxRate(t *testing.T) {
	for _, r := range []int{10, 8, 0} {
		if !sales.IsValidTaxRate(r) {
			t.Errorf("%d%% が無効と判定されました", r)
		}
	}
	for _, r := range []int{5, 3, -1, 100} {
		if sales.IsValidTaxRate(r) {
			t.Errorf("%d%% が有効と判定されました", r)
		}
	}
}
