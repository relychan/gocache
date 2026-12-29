package remotecache

import "encoding/json"

// Codec converts cache values to and from the bytes that are stored in the remote server.
// Implementations must be safe for concurrent use.
type Codec[T any] interface {
	Encode(value T) ([]byte, error)
	Decode(data []byte) (T, error)
}

// JSONCodec encodes values in JSON.
type JSONCodec[T any] struct{}

// Encode the value to JSON.
func (JSONCodec[T]) Encode(value T) ([]byte, error) {
	return json.Marshal(value)
}

// Decode the value from JSON.
func (JSONCodec[T]) Decode(data []byte) (T, error) {
	var value T

	err := json.Unmarshal(data, &value)

	return value, err
}

// StringCodec stores strings as they are.
type StringCodec struct{}

// Encode the string to bytes.
func (StringCodec) Encode(value string) ([]byte, error) {
	return []byte(value), nil
}

// Decode the string from bytes.
func (StringCodec) Decode(data []byte) (string, error) {
	return string(data), nil
}

// BytesCodec stores bytes as they are.
type BytesCodec struct{}

// Encode returns the same bytes.
func (BytesCodec) Encode(value []byte) ([]byte, error) {
	return value, nil
}

// Decode returns the same bytes.
func (BytesCodec) Decode(data []byte) ([]byte, error) {
	return data, nil
}

// DefaultCodec returns the codec that stores string and []byte values as they are, and other types in JSON.
func DefaultCodec[T any]() Codec[T] {
	if codec, ok := any(StringCodec{}).(Codec[T]); ok {
		return codec
	}

	if codec, ok := any(BytesCodec{}).(Codec[T]); ok {
		return codec
	}

	return JSONCodec[T]{}
}
