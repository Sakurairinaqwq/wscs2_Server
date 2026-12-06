package storage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	bolt "go.etcd.io/bbolt"
)

// Tx is valid only during the View or Update callback that supplied it.
// A transaction must be used by one goroutine at a time.
type Tx struct {
	tx *bolt.Tx
}

// Revision identifies the committed database snapshot seen by a read transaction.
// Any successful write advances it, including writes made outside game services.
func (tx *Tx) Revision() uint64 { return uint64(tx.tx.ID()) }

// Get decodes a document into out. Missing buckets are never created by reads.
func (tx *Tx) Get(bucket, key string, out any) error {
	b := tx.tx.Bucket([]byte(bucket))
	if b == nil {
		return fmt.Errorf("storage: get %s/%s: %w", bucket, key, ErrNotFound)
	}
	raw := b.Get([]byte(key))
	if raw == nil {
		return fmt.Errorf("storage: get %s/%s: %w", bucket, key, ErrNotFound)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("storage: decode %s/%s: %w", bucket, key, err)
	}
	return nil
}

// Put creates or replaces a document. It requires an Update transaction.
func (tx *Tx) Put(bucket, key string, value any) error {
	// Marshal before creating a bucket so an unsupported value cannot leave an
	// empty bucket behind if the caller chooses to handle the encoding error.
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("storage: encode %s/%s: %w", bucket, key, err)
	}
	b, err := tx.tx.CreateBucketIfNotExists([]byte(bucket))
	if err != nil {
		return fmt.Errorf("storage: create bucket %s: %w", bucket, err)
	}
	if err := b.Put([]byte(key), raw); err != nil {
		return fmt.Errorf("storage: put %s/%s: %w", bucket, key, err)
	}
	return nil
}

// Delete removes a document. Missing documents are a successful no-op.
func (tx *Tx) Delete(bucket, key string) error {
	if !tx.tx.Writable() {
		return fmt.Errorf("storage: delete %s/%s: %w", bucket, key, bolt.ErrTxNotWritable)
	}
	b := tx.tx.Bucket([]byte(bucket))
	if b == nil {
		return nil
	}
	if err := b.Delete([]byte(key)); err != nil {
		return fmt.Errorf("storage: delete %s/%s: %w", bucket, key, err)
	}
	return nil
}

// NextID returns a durable, monotonically increasing ID within a bucket.
// Allocations are rolled back with the surrounding Update transaction.
func (tx *Tx) NextID(bucket string) (uint64, error) {
	b, err := tx.tx.CreateBucketIfNotExists([]byte(bucket))
	if err != nil {
		return 0, fmt.Errorf("storage: create sequence bucket %s: %w", bucket, err)
	}
	if b.Sequence() == math.MaxUint64 {
		return 0, errors.New("storage: sequence exhausted")
	}
	id, err := b.NextSequence()
	if err != nil {
		return 0, fmt.Errorf("storage: next ID in %s: %w", bucket, err)
	}
	return id, nil
}

// ForEach visits documents in bytewise key order. A missing bucket is empty.
// The callback receives an owned copy of each JSON value and may retain it.
func (tx *Tx) ForEach(bucket string, fn func(key string, raw []byte) error) error {
	b := tx.tx.Bucket([]byte(bucket))
	if b == nil {
		return nil
	}
	return b.ForEach(func(k, v []byte) error {
		if v == nil { // Nested buckets are not JSON documents.
			return nil
		}
		return fn(string(k), bytes.Clone(v))
	})
}
