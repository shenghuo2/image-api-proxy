package proxy

import (
	"encoding/json"
	"fmt"
	"image/color"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func archiveAdminGet(t *testing.T, h *ManagedHandler, path string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Header.Set("Authorization", "Bearer "+testAdminKey)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestAdminArchiveFiltersAndOverview(t *testing.T) {
	h, err := NewManaged(ManagedConfig{AdminKey: testAdminKey, NovelAIToken: testNAIToken, StatePath: filepath.Join(t.TempDir(), "keys.json")})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	base := time.Date(now.Year(), now.Month(), now.Day(), 16, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
	entries := []struct {
		ip, key, group string
		hour           int
	}{
		{"198.51.100.7", "key-a", "group-a", 0},
		{"198.51.100.7", "key-a", "group-a", 1},
		{"203.0.113.24", "key-b", "group-b", 1},
		{"2001:db8::9", "key-b", "group-c", 3},
	}
	for index, item := range entries {
		_, err := h.db.db.Exec("INSERT INTO images(id,group_id,key_id,key_name,ip,created_at,bytes,original,thumbnail) VALUES(?,?,?,?,?,?,?,?,?)", fmt.Sprintf("%032x_%02d", index, index), item.group, item.key, item.key, item.ip, base.Add(time.Duration(item.hour)*time.Hour).Unix(), 1024, "original.png", "thumbnail.jpg")
		if err != nil {
			t.Fatal(err)
		}
	}
	checkCount := func(query string, want int) {
		t.Helper()
		response := archiveAdminGet(t, h, "/admin/images?"+query)
		var list struct {
			Total int `json:"total"`
		}
		if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &list) != nil || list.Total != want {
			t.Fatalf("list %q: status=%d body=%s", query, response.Code, response.Body.String())
		}
	}
	checkCount("ip=198.51.100.7", 2)
	checkCount("ip=198.51.100.7&ip=203.0.113.24", 3)
	checkCount("exclude_ip=198.51.100.7", 2)
	checkCount("exclude_ip=198.51.100.7&exclude_ip=203.0.113.24", 1)
	response := archiveAdminGet(t, h, "/admin/images?ip=198.51.100.7&from="+url.QueryEscape(base.Add(time.Hour).Format(time.RFC3339)))
	var grouped struct {
		Items []archiveImage `json:"items"`
	}
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &grouped) != nil || len(grouped.Items) != 1 || grouped.Items[0].GroupSize != 2 {
		t.Fatalf("group size must include siblings outside the page filter: %s", response.Body.String())
	}
	if response := archiveAdminGet(t, h, "/admin/images?ip=198.51.100.7&exclude_ip=203.0.113.24"); response.Code != 400 {
		t.Fatalf("mixed IP filters accepted: %d", response.Code)
	}
	if response := archiveAdminGet(t, h, "/admin/images?exclude_ip="); response.Code != 400 {
		t.Fatalf("empty IP accepted: %d", response.Code)
	}
	response = archiveAdminGet(t, h, "/admin/images/ips")
	var ips struct {
		Items     []archiveIPCount `json:"items"`
		Truncated bool             `json:"truncated"`
	}
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &ips) != nil || len(ips.Items) != 3 || ips.Items[0].IP != "198.51.100.7" || ips.Items[0].Count != 2 || ips.Truncated {
		t.Fatalf("IP options: status=%d body=%s", response.Code, response.Body.String())
	}
	response = archiveAdminGet(t, h, "/admin/images/ips?q="+url.QueryEscape("2001:DB8"))
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &ips) != nil || len(ips.Items) != 1 || ips.Items[0].IP != "2001:db8::9" {
		t.Fatalf("IP search: status=%d body=%s", response.Code, response.Body.String())
	}
	params := url.Values{"from": {base.Format(time.RFC3339)}, "to": {base.Add(24 * time.Hour).Format(time.RFC3339)}, "offset_minutes": {"-480"}}
	response = archiveAdminGet(t, h, "/admin/images/overview?"+params.Encode())
	var overview struct {
		Count      int64               `json:"count"`
		Bytes      int64               `json:"bytes"`
		IPCount    int64               `json:"ip_count"`
		KeyCount   int64               `json:"key_count"`
		GroupCount int64               `json:"group_count"`
		Hours      []archiveHour       `json:"hours"`
		Keys       []archiveKeySummary `json:"keys"`
	}
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &overview) != nil {
		t.Fatalf("overview: status=%d body=%s", response.Code, response.Body.String())
	}
	if overview.Count != 4 || overview.Bytes != 4096 || overview.IPCount != 3 || overview.KeyCount != 2 || overview.GroupCount != 3 || len(overview.Keys) != 2 || len(overview.Hours) != 3 {
		t.Fatalf("overview counts: %+v", overview)
	}
	if overview.Hours[0].Date != base.Add(8*time.Hour).Format("2006-01-02") || overview.Hours[0].Hour != 0 || overview.Hours[1].Hour != 1 || overview.Hours[1].Count != 2 {
		t.Fatalf("overview hours: %+v", overview.Hours)
	}
	if response := archiveAdminGet(t, h, "/admin/images/overview?from=bad&to=bad&offset_minutes=0"); response.Code != 400 {
		t.Fatalf("invalid overview accepted: %d", response.Code)
	}
	unauthorized := httptest.NewRecorder()
	h.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "/admin/images/ips", nil))
	if unauthorized.Code != 401 {
		t.Fatalf("IP options leaked: %d", unauthorized.Code)
	}
}

func TestArchiveSummaryInvalidatedByInsertAndDelete(t *testing.T) {
	h, err := NewManaged(ManagedConfig{AdminKey: testAdminKey, StatePath: filepath.Join(t.TempDir(), "keys.json")})
	if err != nil {
		t.Fatal(err)
	}
	empty, err := h.archive.imageSummary()
	if err != nil || empty.Count != 0 {
		t.Fatalf("empty summary: %+v, %v", empty, err)
	}
	work := archiveWork{ID: "01234567890123456789012345678901", GroupID: "group", KeyID: "key", IP: "198.51.100.7", Completed: time.Now()}
	if err := os.WriteFile(h.archive.path(work.ID, ".capture"), archiveTestPNG(color.White), 0600); err != nil {
		t.Fatal(err)
	}
	if err := h.archive.process(work); err != nil {
		t.Fatal(err)
	}
	summary, err := h.archive.imageSummary()
	if err != nil || summary == empty || summary.Count != 1 || summary.Bytes == 0 || summary.IPCount != 1 || summary.KeyCount != 1 || summary.GroupCount != 1 {
		t.Fatalf("insert summary: %+v, %v", summary, err)
	}
	repeated, err := h.archive.imageSummary()
	if err != nil || repeated != summary {
		t.Fatal("unchanged archive recomputed its summary")
	}
	id := work.ID + "_00"
	if err := h.archive.deleteImage(id, id+".png", id+".thumb.jpg"); err != nil {
		t.Fatal(err)
	}
	deleted, err := h.archive.imageSummary()
	if err != nil || deleted == summary || deleted.Count != 0 || deleted.Bytes != 0 || deleted.IPCount != 0 || deleted.KeyCount != 0 || deleted.GroupCount != 0 {
		t.Fatalf("delete summary: %+v, %v", deleted, err)
	}
	if summary.Count != 1 {
		t.Fatal("published summary was mutated")
	}
}

func TestAdminArchiveIPListLimit(t *testing.T) {
	h, err := NewManaged(ManagedConfig{AdminKey: testAdminKey, NovelAIToken: testNAIToken, StatePath: filepath.Join(t.TempDir(), "keys.json")})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := h.db.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	createdAt := time.Now().Unix()
	for index := range 501 {
		ip := fmt.Sprintf("2001:db8::%x", index)
		_, err := tx.Exec("INSERT INTO images(id,group_id,key_id,key_name,ip,created_at,bytes,original,thumbnail) VALUES(?,?,?,?,?,?,?,?,?)", fmt.Sprintf("%032x_%02d", index, index%100), "group", "key", "key", ip, createdAt, 1, "a", "b")
		if err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	response := archiveAdminGet(t, h, "/admin/images/ips")
	var result struct {
		Items     []archiveIPCount `json:"items"`
		Truncated bool             `json:"truncated"`
	}
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &result) != nil || len(result.Items) != 500 || !result.Truncated {
		t.Fatalf("limited options: status=%d count=%d truncated=%v", response.Code, len(result.Items), result.Truncated)
	}
	response = archiveAdminGet(t, h, "/admin/images/ips?q="+url.QueryEscape("2001:db8::1f4"))
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &result) != nil || len(result.Items) != 1 || result.Items[0].IP != "2001:db8::1f4" {
		t.Fatalf("search beyond limit: status=%d body=%s", response.Code, response.Body.String())
	}
}
