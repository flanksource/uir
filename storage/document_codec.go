package storage

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"github.com/klauspost/compress/zstd"
	"gorm.io/gorm/schema"
)

// The envelope is a JSON string so existing JSONB and SQLite text columns
// can mix packed documents with ordinary objects. Digests always use the object.
const documentPrefix = `"uir:z1:`
const maxPackedDocument = 256 << 20

type documentSerializer struct{}

func init() { schema.RegisterSerializer("uir_document", documentSerializer{}) }

var encoder, encoderErr = zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedDefault))
var decoder, decoderErr = zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(maxPackedDocument), zstd.WithDecodeAllCapLimit(true))

func (documentSerializer) Value(_ context.Context, _ *schema.Field, _ reflect.Value, value any) (any, error) {
	content, ok := value.(JSON)
	if !ok {
		return nil, fmt.Errorf("unexpected document content %T", value)
	}
	return encodeStoredDocument(content)
}

func encodeStoredDocument(content JSON) (string, error) {
	if len(content) == 0 {
		return "{}", nil
	}
	if !json.Valid(content) {
		return "", invalidJSONError(content)
	}
	if len(content) < 256 || len(content) > maxPackedDocument {
		return string(content), nil
	}
	if encoderErr != nil {
		return "", encoderErr
	}
	packed := packDocument(content)
	frame := encoder.EncodeAll(packed, binary.AppendUvarint(nil, uint64(len(content))))
	if len(documentPrefix)+base64.StdEncoding.EncodedLen(len(frame))+1 >= len(content) {
		return string(content), nil
	}
	return documentPrefix + base64.StdEncoding.EncodeToString(frame) + `"`, nil
}

func (documentSerializer) Scan(ctx context.Context, field *schema.Field, dst reflect.Value, value any) error {
	var raw []byte
	switch v := value.(type) {
	case []byte:
		raw = v
	case string:
		raw = []byte(v)
	default:
		return fmt.Errorf("unexpected stored document type %T", value)
	}
	content, err := decodeStoredDocument(raw)
	if err != nil {
		return fmt.Errorf("read UIR document: %w", err)
	}
	field.ReflectValueOf(ctx, dst).SetBytes(content)
	return nil
}

func decodeStoredDocument(raw []byte) (JSON, error) {
	if !bytes.HasPrefix(raw, []byte(documentPrefix)) {
		var content JSON
		if err := content.Scan(raw); err != nil {
			return nil, err
		}
		if !bytes.HasPrefix(bytes.TrimSpace(content), []byte("{")) {
			return nil, errors.New("expected JSON document object or supported storage version")
		}
		return content, nil
	}
	if decoderErr != nil {
		return nil, decoderErr
	}
	if len(raw) <= len(documentPrefix)+1 || raw[len(raw)-1] != '"' {
		return nil, errors.New("invalid compressed document envelope")
	}
	encoded := raw[len(documentPrefix) : len(raw)-1]
	frame := make([]byte, base64.StdEncoding.DecodedLen(len(encoded)))
	n, err := base64.StdEncoding.Decode(frame, encoded)
	if err != nil {
		return nil, err
	}
	size, k := binary.Uvarint(frame[:n])
	if k <= 0 || size == 0 || size > maxPackedDocument {
		return nil, errors.New("invalid document length")
	}
	packed, err := decoder.DecodeAll(frame[k:n], make([]byte, 0, int(size)))
	if err != nil {
		return nil, err
	}
	return unpackDocument(packed, int(size))
}
