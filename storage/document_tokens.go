package storage

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
)

// Raw control bytes cannot occur in JSON. Token 0 introduces a document-local
// identifier handle, token 1 a canonical range and byte span. Unrecognized
// spellings (including whitespace) pass through verbatim.
const (
	idToken       = 0
	positionToken = 1
	rangePrefix   = `"range":[`
	spanPrefix    = `],"bytes":[`
)

func packDocument(raw []byte) []byte {
	out := make([]byte, 0, len(raw))
	ids := make(map[[32]byte]uint64)
	for len(raw) > 0 {
		i := bytes.IndexByte(raw, '"')
		if i < 0 {
			return append(out, raw...)
		}
		out = append(out, raw[:i]...)
		raw = raw[i:]
		if len(raw) >= 66 && raw[65] == '"' {
			var id [32]byte
			if _, err := hex.Decode(id[:], raw[1:65]); err == nil && !bytes.ContainsAny(raw[1:65], "ABCDEF") {
				handle, seen := ids[id]
				if !seen {
					handle = uint64(len(ids))
					ids[id] = handle
				}
				out = binary.AppendUvarint(append(out, idToken), handle)
				if !seen {
					out = append(out, id[:]...)
				}
				raw = raw[66:]
				continue
			}
		}
		if bytes.HasPrefix(raw, []byte(rangePrefix)) {
			if values, n := readPosition(raw); n != 0 {
				out = append(out, positionToken)
				for _, v := range values {
					out = binary.AppendUvarint(out, v)
				}
				raw = raw[n:]
				continue
			}
		}
		out = append(out, '"')
		raw = raw[1:]
	}
	return out
}

func readPosition(raw []byte) (values [6]uint64, n int) {
	n = len(rangePrefix)
	for i := range values {
		if i == 4 {
			if !bytes.HasPrefix(raw[n:], []byte(spanPrefix)) {
				return values, 0
			}
			n += len(spanPrefix)
		} else if i != 0 {
			if n >= len(raw) || raw[n] != ',' {
				return values, 0
			}
			n++
		}
		start := n
		for n < len(raw) && raw[n] >= '0' && raw[n] <= '9' {
			n++
		}
		if n == start || n-start > 9 || (n-start > 1 && raw[start] == '0') {
			return values, 0
		}
		for _, c := range raw[start:n] {
			values[i] = values[i]*10 + uint64(c-'0')
		}
	}
	if n >= len(raw) || raw[n] != ']' || values[2] < values[0] || values[5] < values[4] {
		return values, 0
	}
	values[2] -= values[0]
	values[5] -= values[4]
	return values, n + 1
}

var errInvalidDocumentToken = errors.New("invalid compact document token")

func unpackDocument(raw []byte, size int) (JSON, error) {
	out := make([]byte, 0, size)
	var ids [][32]byte
	for len(raw) > 0 {
		i := bytes.IndexAny(raw, "\x00\x01")
		if i < 0 {
			out = append(out, raw...)
			break
		}
		out = append(out, raw[:i]...)
		token := raw[i]
		raw = raw[i+1:]
		if token == idToken {
			h, n := binary.Uvarint(raw)
			if n <= 0 || h > uint64(len(ids)) {
				return nil, errInvalidDocumentToken
			}
			raw = raw[n:]
			if h == uint64(len(ids)) {
				if len(raw) < 32 {
					return nil, errInvalidDocumentToken
				}
				ids = append(ids, [32]byte(raw[:32]))
				raw = raw[32:]
			}
			out = append(hex.AppendEncode(append(out, '"'), ids[h][:]), '"')
		} else {
			var err error
			out, raw, err = expandPosition(out, raw)
			if err != nil {
				return nil, err
			}
		}
		if len(out) > size {
			return nil, errInvalidDocumentToken
		}
	}
	if len(out) != size || !json.Valid(out) {
		return nil, errInvalidDocumentToken
	}
	return out, nil
}

func expandPosition(out, raw []byte) ([]byte, []byte, error) {
	out = append(out, rangePrefix...)
	var values [6]uint64
	for i := range values {
		v, n := binary.Uvarint(raw)
		if n <= 0 || v > 999999999 {
			return nil, nil, errInvalidDocumentToken
		}
		raw = raw[n:]
		if i == 4 {
			out = append(out, spanPrefix...)
		} else if i != 0 {
			out = append(out, ',')
		}
		switch i {
		case 2:
			v += values[0]
		case 5:
			v += values[4]
		}
		values[i] = v
		out = strconv.AppendUint(out, v, 10)
	}
	return append(out, ']'), raw, nil
}
