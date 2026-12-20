package passkey

import (
	"errors"
	"fmt"
	"math"
)

// A minimal CBOR (RFC 8949) decoder for what WebAuthn sends: the
// attestation object, COSE keys and extension maps. Values decode to
//
//	int64            unsigned and negative integers
//	[]byte           byte strings
//	string           text strings
//	[]any            arrays
//	map[any]any      maps (keys int64 or string)
//	bool, nil        simple values (undefined is nil too)
//	float64          floats
//
// Tags are unwrapped to their content. Indefinite lengths are refused:
// CTAP2 encodes canonically and never uses them.

const cborMaxDepth = 16

var errCBORTruncated = errors.New("CBOR data is truncated")

type cborDecoder struct {
	data []byte
	pos  int
}

// cborDecodeFirst decodes the first item in data and returns the bytes
// after it.
func cborDecodeFirst(data []byte) (any, []byte, error) {
	d := &cborDecoder{data: data}
	v, err := d.value(0)
	if err != nil {
		return nil, nil, err
	}
	return v, data[d.pos:], nil
}

// cborDecode decodes data, which must hold exactly one item.
func cborDecode(data []byte) (any, error) {
	v, rest, err := cborDecodeFirst(data)
	if err != nil {
		return nil, err
	}
	if len(rest) > 0 {
		return nil, fmt.Errorf("CBOR data has %d trailing bytes", len(rest))
	}
	return v, nil
}

func (d *cborDecoder) take(n uint64) ([]byte, error) {
	if n > uint64(len(d.data)-d.pos) {
		return nil, errCBORTruncated
	}
	b := d.data[d.pos : d.pos+int(n)]
	d.pos += int(n)
	return b, nil
}

// head reads an item's major type and argument.
func (d *cborDecoder) head() (major byte, info byte, arg uint64, err error) {
	b, err := d.take(1)
	if err != nil {
		return 0, 0, 0, err
	}
	major, info = b[0]>>5, b[0]&0x1f
	switch {
	case info < 24:
		return major, info, uint64(info), nil
	case info <= 27:
		raw, err := d.take(1 << (info - 24))
		if err != nil {
			return 0, 0, 0, err
		}
		for _, c := range raw {
			arg = arg<<8 | uint64(c)
		}
		return major, info, arg, nil
	case info == 31:
		return 0, 0, 0, errors.New("CBOR indefinite lengths are not supported")
	default:
		return 0, 0, 0, fmt.Errorf("CBOR reserved additional info %d", info)
	}
}

func (d *cborDecoder) value(depth int) (any, error) {
	if depth > cborMaxDepth {
		return nil, errors.New("CBOR data is nested too deeply")
	}
	major, info, arg, err := d.head()
	if err != nil {
		return nil, err
	}
	switch major {
	case 0:
		if arg > math.MaxInt64 {
			return nil, errors.New("CBOR integer overflows int64")
		}
		return int64(arg), nil
	case 1:
		if arg > math.MaxInt64 {
			return nil, errors.New("CBOR integer overflows int64")
		}
		return -1 - int64(arg), nil
	case 2:
		b, err := d.take(arg)
		if err != nil {
			return nil, err
		}
		return append([]byte{}, b...), nil
	case 3:
		b, err := d.take(arg)
		if err != nil {
			return nil, err
		}
		return string(b), nil
	case 4:
		if arg > uint64(len(d.data)-d.pos) { // every item is at least one byte
			return nil, errCBORTruncated
		}
		out := make([]any, 0, arg)
		for i := uint64(0); i < arg; i++ {
			v, err := d.value(depth + 1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case 5:
		if arg > uint64(len(d.data)-d.pos)/2 {
			return nil, errCBORTruncated
		}
		out := make(map[any]any, arg)
		for i := uint64(0); i < arg; i++ {
			k, err := d.value(depth + 1)
			if err != nil {
				return nil, err
			}
			switch k.(type) {
			case int64, string:
			default:
				return nil, fmt.Errorf("CBOR map key of type %T is not supported", k)
			}
			v, err := d.value(depth + 1)
			if err != nil {
				return nil, err
			}
			if _, dup := out[k]; dup {
				return nil, fmt.Errorf("CBOR map has duplicate key %v", k)
			}
			out[k] = v
		}
		return out, nil
	case 6:
		return d.value(depth + 1)
	default: // 7: simple values and floats
		switch info {
		case 20:
			return false, nil
		case 21:
			return true, nil
		case 22, 23:
			return nil, nil
		case 25:
			return float64(halfToFloat(uint16(arg))), nil
		case 26:
			return float64(math.Float32frombits(uint32(arg))), nil
		case 27:
			return math.Float64frombits(arg), nil
		default:
			return nil, fmt.Errorf("CBOR simple value %d is not supported", arg)
		}
	}
}

func halfToFloat(h uint16) float32 {
	sign := uint32(h>>15) << 31
	exp := uint32(h>>10) & 0x1f
	frac := uint32(h) & 0x3ff
	switch exp {
	case 0:
		f := float32(frac) / 1024 / 16384
		if sign != 0 {
			return -f
		}
		return f
	case 0x1f:
		return math.Float32frombits(sign | 0x7f800000 | frac<<13)
	}
	return math.Float32frombits(sign | (exp+112)<<23 | frac<<13)
}
