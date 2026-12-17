package stationtask

import (
	"context"
	"database/sql"
	"strings"
)

type imageCacheSnapshot struct {
	Blocked     bool     `json:"blocked"`
	Referenced  bool     `json:"referenced"`
	PlanExpired bool     `json:"plan_expired"`
	Digests     []string `json:"digests"`
	Workspaces  []string `json:"workspaces"`
	Directories []string `json:"directories"`
}

// The caller must keep the single registry writer fenced between checking
// the snapshot and detaching an inactive cache directory.
func readImageCache(ctx context.Context, db *sql.Conn, digest, workspace string) (imageCacheSnapshot, error) {
	snapshot := imageCacheSnapshot{Digests: []string{}, Workspaces: []string{}, Directories: []string{}}
	if (digest != "" && !desktopDigest.MatchString(digest)) || len(workspace) > 4096 || strings.ContainsRune(workspace, 0) {
		return snapshot, badImagePrepare
	}
	planCutoff := desktopJournalTime() - 3600
	// Evaluate task protection once before checking historical plans. Inlining
	// the correlated lookup made the registry rescan the task history for each plan.
	rows, err := db.QueryContext(ctx, `WITH active_tasks AS MATERIALIZED (
		SELECT d.task_id,d.document FROM flash_details d JOIN tasks t ON t.id=d.task_id
		WHERE t.state IN ('queued','running') OR EXISTS (SELECT 1 FROM flash_resource_holds h WHERE h.task_id=d.task_id)
	), keep_documents AS MATERIALIZED (
		SELECT document FROM active_tasks UNION ALL
		SELECT p.document FROM flash_plans p WHERE p.created>=?
			OR p.id IN (SELECT json_extract(document,'$.plan_id') FROM active_tasks)
			OR json_extract(p.document,'$.selection_task_id') IN (SELECT task_id FROM active_tasks)
	)
	SELECT 'pool',resource FROM flash_resource_holds WHERE resource='flash-cache-pool:local'
		OR (resource LIKE 'flash-image:%' AND state='recovery')
	UNION ALL SELECT 'pool','' FROM active_tasks WHERE json_extract(document,'$.operation')='image-import'
	UNION ALL SELECT 'digest',sha256 FROM transfer_artifacts WHERE state='claimed' AND sha256 IS NOT NULL
	UNION ALL SELECT 'digest',substr(resource,length('flash-image:')+1) FROM flash_resource_holds WHERE resource LIKE 'flash-image:%'
	UNION ALL SELECT 'digest',a.sha256 FROM tasks t JOIN task_targets s ON s.task_id=t.id
		JOIN transfer_artifacts a ON s.connection_id IN ('image-prepare:' || a.id, 'image-workspace:' || a.id)
		WHERE t.kind='image-prepare' AND t.state IN ('queued','running')
	UNION ALL SELECT 'workspace',json_extract(document,'$.workspace') FROM keep_documents
		WHERE json_type(document,'$.workspace')='text'
	UNION ALL SELECT 'workspace',v.value FROM keep_documents d, json_each(d.document,'$.source_workspaces') v WHERE v.type='text'
	UNION ALL SELECT 'directory',id FROM transfer_artifacts WHERE name LIKE '%.directory' AND state IN ('ready','claimed')
	UNION ALL SELECT 'reference',sha256 FROM transfer_artifacts WHERE sha256=? AND state IN ('ready','claimed')
	UNION ALL SELECT 'expired-plan','' WHERE EXISTS (
		SELECT 1 FROM flash_plans WHERE created<? AND json_extract(document,'$.workspace')=NULLIF(?,''))`,
		planCutoff, digest, planCutoff, workspace)
	if err != nil {
		return snapshot, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, value string
		if err := rows.Scan(&kind, &value); err != nil {
			return snapshot, err
		}
		switch kind {
		case "pool":
			snapshot.Blocked = true
		case "reference":
			snapshot.Referenced = true
		case "expired-plan":
			snapshot.PlanExpired = true
		case "digest":
			if desktopDigest.MatchString(value) {
				snapshot.Digests = append(snapshot.Digests, value)
			}
		case "workspace":
			if strings.TrimSpace(value) != "" {
				snapshot.Workspaces = append(snapshot.Workspaces, value)
			}
		case "directory":
			if taskReceiptID.MatchString(value) {
				snapshot.Directories = append(snapshot.Directories, value)
			}
		}
	}
	return snapshot, rows.Err()
}
