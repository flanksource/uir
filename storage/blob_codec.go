package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

const blobPrefix = "\x00uir:blob:z1\x00"

type blobSerializer struct{}

func init() { schema.RegisterSerializer("uir_blob", blobSerializer{}) }

func (blobSerializer) Value(_ context.Context, _ *schema.Field, _ reflect.Value, value any) (any, error) {
	raw, ok := value.([]byte)
	if !ok {
		return nil, fmt.Errorf("unexpected blob type %T", value)
	}
	return encodeBlob(raw)
}

func encodeBlob(raw []byte) ([]byte, error) {
	if len(raw) < 256 || len(raw) > maxPackedDocument {
		return raw, nil
	}
	if encoderErr != nil {
		return nil, encoderErr
	}
	frame := encoder.EncodeAll(raw, binary.AppendUvarint([]byte(blobPrefix), uint64(len(raw))))
	if len(frame) >= len(raw) {
		return raw, nil
	}
	return frame, nil
}

func (blobSerializer) Scan(ctx context.Context, field *schema.Field, dst reflect.Value, value any) error {
	raw, ok := value.([]byte)
	if !ok {
		return fmt.Errorf("unexpected stored blob type %T", value)
	}
	field.ReflectValueOf(ctx, dst).SetBytes(bytes.Clone(raw))
	return nil
}

// A raw source may itself start with the version marker. Its content hash
// disambiguates that case, including binary files written by older builds.
func (blob *SourceBlob) AfterFind(_ *gorm.DB) error { return blob.decode() }

func (blob *SourceBlob) decode() error {
	if !bytes.HasPrefix(blob.Content, []byte(blobPrefix)) {
		return nil
	}
	digest := sha256.Sum256(blob.Content)
	if hex.EncodeToString(digest[:]) == blob.ContentHash {
		return nil
	}
	if decoderErr != nil {
		return decoderErr
	}
	frame := blob.Content[len(blobPrefix):]
	length, n := binary.Uvarint(frame)
	if n <= 0 || length == 0 || length > maxPackedDocument {
		return errors.New("invalid compressed source length")
	}
	content, err := decoder.DecodeAll(frame[n:], make([]byte, 0, int(length)))
	if err != nil {
		return fmt.Errorf("decode source blob %s: %w", blob.ContentHash, err)
	}
	if uint64(len(content)) != length {
		return errors.New("compressed source length mismatch")
	}
	blob.Content = content
	return nil
}
