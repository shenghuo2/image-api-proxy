package proxy

import "time"

// All-time aggregates are shared by stats and overview polling. Published
// summaries are immutable; every successful image insert/delete invalidates them.
type archiveSummary struct {
	Count, Bytes, IPCount, KeyCount, GroupCount int64
	Keys                                        []archiveKeySummary
}

func (a *archiveManager) invalidateSummary() {
	a.summaryMu.Lock()
	a.summary = nil
	a.summaryMu.Unlock()
}

func (a *archiveManager) imageSummary() (*archiveSummary, error) {
	a.summaryMu.Lock()
	defer a.summaryMu.Unlock()
	if a.summary != nil {
		return a.summary, nil
	}
	// Keep all aggregates in one snapshot, even when the archive worker is busy.
	tx, err := a.db.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	summary := &archiveSummary{Keys: []archiveKeySummary{}}
	if err := tx.QueryRow("SELECT COUNT(DISTINCT NULLIF(ip,'')) FROM images").Scan(&summary.IPCount); err != nil {
		return nil, err
	}
	if err := tx.QueryRow("SELECT COUNT(DISTINCT group_id) FROM images").Scan(&summary.GroupCount); err != nil {
		return nil, err
	}
	rows, err := tx.Query("SELECT key_id,MAX(key_name),COUNT(*),COALESCE(SUM(bytes),0),COUNT(DISTINCT ip),MAX(created_at) FROM images GROUP BY key_id ORDER BY COUNT(*) DESC,key_id")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var item archiveKeySummary
		var latest int64
		if err := rows.Scan(&item.KeyID, &item.KeyName, &item.Count, &item.Bytes, &item.IPCount, &latest); err != nil {
			_ = rows.Close()
			return nil, err
		}
		item.LatestAt = time.Unix(latest, 0).UTC()
		summary.Keys = append(summary.Keys, item)
		summary.Count += item.Count
		summary.Bytes += item.Bytes
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return nil, err
	}
	summary.KeyCount = int64(len(summary.Keys))
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	a.summary = summary
	return summary, nil
}
