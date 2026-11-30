package virtual

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/metap-org/metap/pkg/kit/scope"
)

// Memory is the reference Repository: records in a slice. It exists for tests of services that
// declare virtual entities and as the model every real store is checked against (virtualtest.Run).
type Memory struct {
	Caps Capabilities
	// DimFields maps a scope type to the data field that holds it, for records written through Writer.
	DimFields map[string]string

	mu   sync.Mutex
	rows []memRow
}

type memRow struct {
	tenant string
	dims   map[string]string
	rec    Record
}

// Add stores rec for a tenant. dims gives the record's value on each scope dimension ("zone": id).
func (m *Memory) Add(tenant string, dims map[string]string, rec Record) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows = append(m.rows, memRow{tenant: tenant, dims: dims, rec: rec})
}

func (m *Memory) Capabilities() Capabilities { return m.Caps }

func (m *Memory) visible(s scope.Scope) []Record {
	var out []Record
	for _, r := range m.rows {
		if r.tenant != s.Tenant() {
			continue
		}
		ok := true
		for dim := range s.Limits() {
			if !s.Allows(dim, r.dims[dim]) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, r.rec)
		}
	}
	return out
}

func (m *Memory) Find(_ context.Context, q Query) (Page, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var matched []Record
	for _, r := range m.visible(q.Scope) {
		if matches(r, q) {
			matched = append(matched, r)
		}
	}
	key := func(r Record) string {
		if q.Sort != nil {
			return fmt.Sprint(r.Data[*q.Sort])
		}
		return r.ID.String()
	}
	sort.SliceStable(matched, func(i, j int) bool { return key(matched[i]) < key(matched[j]) })

	start := int(q.Offset)
	if q.Cursor != nil {
		n, err := strconv.Atoi(*q.Cursor)
		if err != nil || n < 0 {
			return Page{}, fmt.Errorf("invalid cursor %q", *q.Cursor)
		}
		start = n
	}
	if start > len(matched) {
		start = len(matched)
	}
	end := start + int(q.Limit)
	page := Page{}
	if end < len(matched) {
		next := strconv.Itoa(end)
		page.NextCursor = &next
	} else {
		end = len(matched)
	}
	page.Records = matched[start:end]
	if q.WithTotal {
		total := int64(len(matched))
		page.Total = &total
	}
	return page, nil
}

func matches(r Record, q Query) bool {
	for _, kv := range q.Filters {
		if fmt.Sprint(r.Data[kv[0]]) != kv[1] {
			return false
		}
	}
	if q.Search != nil {
		term := strings.ToLower(*q.Search)
		found := false
		for _, v := range r.Data {
			if s, ok := v.(string); ok && strings.Contains(strings.ToLower(s), term) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func (m *Memory) FindOne(_ context.Context, s scope.Scope, id uuid.UUID) (Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.visible(s) {
		if r.ID == id {
			return r, nil
		}
	}
	return Record{}, ErrNotFound
}

// Aggregate answers one group holding the count of the visible records.
func (m *Memory) Aggregate(_ context.Context, q AggQuery) ([]json.RawMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return []json.RawMessage{json.RawMessage(fmt.Sprintf(`{"count":%d}`, len(m.visible(q.Scope))))}, nil
}

// dimsOf reads a record's scope dimensions from its data through DimFields.
func (m *Memory) dimsOf(data map[string]any) map[string]string {
	out := map[string]string{}
	for typ, field := range m.DimFields {
		if v, ok := data[field]; ok {
			out[typ] = fmt.Sprint(v)
		}
	}
	return out
}

var _ Writer = (*Memory)(nil)

func (m *Memory) Insert(_ context.Context, s scope.Scope, rec Record) (Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows = append(m.rows, memRow{tenant: s.Tenant(), dims: m.dimsOf(rec.Data), rec: rec})
	return rec, nil
}

func (m *Memory) index(s scope.Scope, id uuid.UUID) int {
	for i, r := range m.rows {
		if r.rec.ID != id || r.tenant != s.Tenant() {
			continue
		}
		ok := true
		for dim := range s.Limits() {
			if !s.Allows(dim, r.dims[dim]) {
				ok = false
			}
		}
		if ok {
			return i
		}
	}
	return -1
}

func (m *Memory) Update(_ context.Context, s scope.Scope, id uuid.UUID, expected int32, patch map[string]any) (Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.index(s, id)
	if i < 0 {
		return Record{}, ErrNotFound
	}
	row := &m.rows[i]
	if row.rec.Version != expected {
		return Record{}, ErrVersionConflict
	}
	data := map[string]any{}
	for k, v := range row.rec.Data {
		data[k] = v
	}
	for k, v := range patch {
		data[k] = v
	}
	row.rec.Data = data
	row.rec.Version++
	row.dims = m.dimsOf(data)
	return row.rec, nil
}

func (m *Memory) Delete(_ context.Context, s scope.Scope, id uuid.UUID, expected int32) (Record, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.index(s, id)
	if i < 0 {
		return Record{}, ErrNotFound
	}
	if m.rows[i].rec.Version != expected {
		return Record{}, ErrVersionConflict
	}
	rec := m.rows[i].rec
	m.rows = append(m.rows[:i], m.rows[i+1:]...)
	return rec, nil
}
