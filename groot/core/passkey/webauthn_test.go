package passkey

import (
	"encoding/hex"
	"reflect"
	"testing"
)

// RFC 8949 Appendix A examples.
func TestCBORDecode(t *testing.T) {
	for _, tc := range []struct {
		hex  string
		want any
	}{
		{"00", int64(0)},
		{"17", int64(23)},
		{"1818", int64(24)},
		{"1903e8", int64(1000)},
		{"1a000f4240", int64(1000000)},
		{"1b000000e8d4a51000", int64(1000000000000)},
		{"20", int64(-1)},
		{"3903e7", int64(-1000)},
		{"f90000", 0.0},
		{"f93c00", 1.0},
		{"f9c400", -4.0},
		{"f90001", 5.960464477539063e-8},
		{"fa47c35000", 100000.0},
		{"fb3ff199999999999a", 1.1},
		{"f4", false},
		{"f5", true},
		{"f6", nil},
		{"40", []byte{}},
		{"4401020304", []byte{1, 2, 3, 4}},
		{"6449455446", "IETF"},
		{"62c3bc", "\u00fc"},
		{"83010203", []any{int64(1), int64(2), int64(3)}},
		{"8301820203820405", []any{int64(1), []any{int64(2), int64(3)}, []any{int64(4), int64(5)}}},
		{"a201020304", map[any]any{int64(1): int64(2), int64(3): int64(4)}},
		{"a26161016162820203", map[any]any{"a": int64(1), "b": []any{int64(2), int64(3)}}},
		{"c11a514b67b0", int64(1363896240)}, // tag 1 unwrapped
	} {
		raw, _ := hex.DecodeString(tc.hex)
		got, err := cborDecode(raw)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s = %#v, %v; want %#v", tc.hex, got, err, tc.want)
		}
	}
}

func TestCBORRefusesBadInput(t *testing.T) {
	for _, h := range []string{
		"",                   // empty
		"1903",               // truncated argument
		"44010203",           // byte string longer than the data
		"9b00000000ffffffff", // array claims more items than bytes
		"5f",                 // indefinite length
		"a20102",             // map missing a value
		"a201020103",         // duplicate key
		"a1820102 03",        // array as a map key
		"0001",               // trailing bytes
		"1bffffffffffffffff", // overflows int64
	} {
		raw, _ := hex.DecodeString(stripSpaces(h))
		if v, err := cborDecode(raw); err == nil {
			t.Errorf("%q decoded to %#v", h, v)
		}
	}
	// Nesting deeper than the limit.
	deep := make([]byte, 40)
	for i := range deep {
		deep[i] = 0x81
	}
	if _, err := cborDecode(append(deep, 0)); err == nil {
		t.Error("deep nesting decoded")
	}
}

func stripSpaces(s string) string {
	out := []byte{}
	for i := 0; i < len(s); i++ {
		if s[i] != ' ' {
			out = append(out, s[i])
		}
	}
	return string(out)
}

func TestDescribeAndDeviceName(t *testing.T) {
	for _, tc := range []struct {
		deviceType string
		transports []string
		kind       Kind
		label      string
	}{
		{"singleDevice", []string{"usb", "nfc"}, KindSecurityKey, "Security key (USB, NFC)"},
		{"singleDevice", []string{"ble"}, KindSecurityKey, "Security key (Bluetooth)"},
		{"multiDevice", []string{"usb", "internal"}, KindSynced, "Synced passkey"},
		{"singleDevice", []string{"internal"}, KindDevice, "Device-bound passkey"},
		{"", []string{}, KindDevice, "Device-bound passkey"},
	} {
		if k, l := describe(tc.deviceType, tc.transports); k != tc.kind || l != tc.label {
			t.Errorf("describe(%s, %v) = %s %q", tc.deviceType, tc.transports, k, l)
		}
	}
	for _, tc := range []struct {
		attachment string
		transports []string
		want       string
	}{
		{"platform", []string{"usb"}, "This device"},
		{"cross-platform", []string{"nfc", "usb"}, "Security key (USB)"},
		{"", []string{"nfc"}, "Security key (NFC)"},
		{"", []string{"ble"}, "Security key (Bluetooth)"},
		{"", nil, "Security key"},
	} {
		if got := deviceName(tc.attachment, tc.transports); got != tc.want {
			t.Errorf("deviceName(%q, %v) = %q, want %q", tc.attachment, tc.transports, got, tc.want)
		}
	}
}
