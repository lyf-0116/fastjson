package fastjson

import (
	"strconv"
	"strings"
)

// findKV returns the index of the entry whose decoded key equals key, or -1.
// It is the single key-resolution path shared by Object.Get, Object.Set and
// Object.Del. Parsed keys are decoded on demand without rewriting the stored
// raw key, so lookup results do not depend on which operation ran first.
func (o *Object) findKV(key string) int {
	if o == nil {
		return -1
	}
	kvs := o.kvs
	if strings.IndexByte(key, '\\') < 0 {
		// Fast path for caller keys without escape sequences: a stored key
		// without escapes compares directly, while escaped parsed keys are
		// decoded and compared.
		for i := range kvs {
			kv := &kvs[i]
			if !kv.raw || strings.IndexByte(kv.k, '\\') < 0 {
				if kv.k == key {
					return i
				}
				continue
			}
			if kv.equalsKey(key) {
				return i
			}
		}
		return -1
	}
	for i := range kvs {
		if kvs[i].equalsKey(key) {
			return i
		}
	}
	return -1
}

// Del deletes the entry with the given key from o.
func (o *Object) Del(key string) {
	if o == nil {
		return
	}
	if i := o.findKV(key); i >= 0 {
		o.kvs = append(o.kvs[:i], o.kvs[i+1:]...)
	}
}

// Del deletes the entry with the given key from array or object v.
func (v *Value) Del(key string) {
	if v == nil {
		return
	}
	if v.t == TypeObject {
		v.o.Del(key)
		return
	}
	if v.t == TypeArray {
		n, err := strconv.Atoi(key)
		if err != nil || n < 0 || n >= len(v.a) {
			return
		}
		v.a = append(v.a[:n], v.a[n+1:]...)
	}
}

// Set sets (key, value) entry in the o.
//
// The value must be unchanged during o lifetime.
func (o *Object) Set(key string, value *Value) {
	if o == nil {
		return
	}
	if value == nil {
		value = valueNull
	}
	if i := o.findKV(key); i >= 0 {
		// Substitute the already existing entry with the given key.
		o.kvs[i].v = value
		return
	}

	// Add new entry.
	kv := o.getKV()
	kv.k = key
	kv.raw = false
	kv.kd = ""
	kv.v = value
}

// Set sets (key, value) entry in the array or object v.
//
// The value must be unchanged during v lifetime.
func (v *Value) Set(key string, value *Value) {
	if v == nil {
		return
	}
	if v.t == TypeObject {
		v.o.Set(key, value)
		return
	}
	if v.t == TypeArray {
		idx, err := strconv.Atoi(key)
		if err != nil || idx < 0 {
			return
		}
		v.SetArrayItem(idx, value)
	}
}

// SetArrayItem sets the value in the array v at idx position.
//
// The value must be unchanged during v lifetime.
func (v *Value) SetArrayItem(idx int, value *Value) {
	if v == nil || v.t != TypeArray {
		return
	}
	for idx >= len(v.a) {
		v.a = append(v.a, valueNull)
	}
	if value == nil {
		value = valueNull
	}
	v.a[idx] = value
}
