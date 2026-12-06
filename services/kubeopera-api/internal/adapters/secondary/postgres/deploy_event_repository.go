package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

type DeployEventRepository struct {
	db *sql.DB
}

func NewDeployEventRepository(db *sql.DB) *DeployEventRepository {
	return &DeployEventRepository{db: db}
}

const deployEventColumns = `id, app_id, app_name, tenant_id, cloud_space_id, kind, version, image,
	commit_sha, actor_kind, actor_id, actor_email, detail, created_at`

const maxDeployEvents = 200

// typedDeployEvents works out each event's change type and what it replaced.
// The previous image comes from the app's whole history, so a time filter
// belongs outside this. $1 tenant, $2 cloudspace and $3 app are "" for any.
//
// An update is a new version when the image or version differs from the
// app's event before it. With no event before it (an app older than this
// feed), it's whatever the event itself recorded changing.
const typedDeployEvents = `WITH history AS (
		SELECT e.*,
			LAG(e.image) OVER w AS previous_image,
			LAG(e.version) OVER w AS previous_version
		FROM app_deploy_events e
		WHERE ($1 = '' OR e.tenant_id = $1)
		  AND ($2 = '' OR e.cloud_space_id = $2)
		  AND ($3 = '' OR e.app_id = $3)
		WINDOW w AS (PARTITION BY e.app_id ORDER BY e.created_at, e.id)
	), typed AS (
		SELECT h.*,
			CASE h.kind
				WHEN 'create' THEN 'new_app'
				WHEN 'image' THEN 'new_version'
				WHEN 'rollback' THEN 'rollback'
				WHEN 'scale' THEN 'scale'
				WHEN 'delete' THEN 'removed'
				ELSE CASE
					WHEN h.previous_image IS NULL AND h.detail->'changed' @> '["image"]' THEN 'new_version'
					WHEN h.previous_image IS NOT NULL AND (h.image <> h.previous_image OR h.version <> h.previous_version) THEN 'new_version'
					ELSE 'settings'
				END
			END AS change_type,
			NOT EXISTS (SELECT 1 FROM apps a WHERE a.id = h.app_id) AS app_deleted
		FROM history h
	)`

// deployEventBounds adds the filters that apply after typing, numbered from $4.
func deployEventBounds(f ports.DeployEventFilter) (string, []interface{}) {
	since := f.Since
	if since.IsZero() {
		since = time.Unix(0, 0)
	}
	args := []interface{}{f.TenantID, f.CloudSpaceID, f.AppID, since}
	where := "created_at >= $4"
	if !f.Until.IsZero() {
		args = append(args, f.Until)
		where += fmt.Sprintf(" AND created_at < $%d", len(args))
	}
	if f.AppSearch != "" {
		args = append(args, "%"+likeEscaper.Replace(f.AppSearch)+"%")
		where += fmt.Sprintf(` AND app_name ILIKE $%d ESCAPE '\'`, len(args))
	}
	return where, args
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func scanDeployEvent(row scanner, extra ...interface{}) (*models.DeployEvent, error) {
	e := &models.DeployEvent{}
	var kind, actorKind string
	var detail []byte
	dest := append([]interface{}{&e.ID, &e.AppID, &e.AppName, &e.TenantID, &e.CloudSpaceID, &kind, &e.Version, &e.Image,
		&e.Commit, &actorKind, &e.ActorID, &e.ActorEmail, &detail, &e.CreatedAt}, extra...)
	if err := row.Scan(dest...); err != nil {
		return nil, err
	}
	e.Kind, e.ActorKind = models.DeployKind(kind), models.ActorKind(actorKind)
	if len(detail) > 0 && string(detail) != "{}" {
		_ = json.Unmarshal(detail, &e.Detail)
	}
	return e, nil
}

func (r *DeployEventRepository) Record(ctx context.Context, e *models.DeployEvent) error {
	if e.ID == "" {
		e.ID = uuid.New().String()
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now()
	}
	detail := []byte("{}")
	if len(e.Detail) > 0 {
		b, err := json.Marshal(e.Detail)
		if err != nil {
			return fmt.Errorf("encode deploy event detail: %w", err)
		}
		detail = b
	}
	_, err := r.db.ExecContext(ctx, fmt.Sprintf(`INSERT INTO app_deploy_events (%s)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`, deployEventColumns),
		e.ID, e.AppID, e.AppName, e.TenantID, e.CloudSpaceID, string(e.Kind), e.Version, e.Image,
		e.Commit, string(e.ActorKind), e.ActorID, e.ActorEmail, detail, e.CreatedAt)
	return err
}

func (r *DeployEventRepository) List(ctx context.Context, f ports.DeployEventFilter) ([]*models.DeployEvent, error) {
	limit := f.Limit
	if limit <= 0 || limit > maxDeployEvents {
		limit = maxDeployEvents
	}
	where, args := deployEventBounds(f)
	if len(f.ChangeTypes) > 0 {
		types := make([]string, len(f.ChangeTypes))
		for i, t := range f.ChangeTypes {
			types[i] = string(t)
		}
		args = append(args, pq.Array(types))
		where += fmt.Sprintf(" AND change_type = ANY($%d)", len(args))
	}
	args = append(args, limit, f.Offset)
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`%s SELECT %s, previous_image, previous_version, change_type, app_deleted
		FROM typed WHERE %s
		ORDER BY created_at DESC, id DESC
		LIMIT $%d OFFSET $%d`, typedDeployEvents, deployEventColumns, where, len(args)-1, len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*models.DeployEvent, 0)
	for rows.Next() {
		var previousImage, previousVersion sql.NullString
		var changeType string
		var appDeleted bool
		e, err := scanDeployEvent(rows, &previousImage, &previousVersion, &changeType, &appDeleted)
		if err != nil {
			return nil, err
		}
		e.PreviousImage, e.PreviousVersion = previousImage.String, previousVersion.String
		e.ChangeType, e.AppDeleted = models.ChangeType(changeType), appDeleted
		out = append(out, e)
	}
	return out, rows.Err()
}

func (r *DeployEventRepository) Summarize(ctx context.Context, f ports.DeployEventFilter) (models.DeploySummary, error) {
	summary := models.DeploySummary{ByType: map[models.ChangeType]int{}}
	where, args := deployEventBounds(f)
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`%s SELECT change_type, app_deleted, count(*)
		FROM typed WHERE %s GROUP BY 1, 2`, typedDeployEvents, where), args...)
	if err != nil {
		return summary, err
	}
	defer rows.Close()
	for rows.Next() {
		var changeType string
		var appDeleted bool
		var n int
		if err := rows.Scan(&changeType, &appDeleted, &n); err != nil {
			return summary, err
		}
		summary.Add(models.ChangeType(changeType), appDeleted, n)
	}
	return summary, rows.Err()
}

func (r *DeployEventRepository) LatestByApp(ctx context.Context, tenantID string, appIDs []string) (map[string]*models.DeployEvent, error) {
	out := map[string]*models.DeployEvent{}
	if len(appIDs) == 0 {
		return out, nil
	}
	args := []interface{}{tenantID}
	placeholders := make([]string, len(appIDs))
	for i, id := range appIDs {
		args = append(args, id)
		placeholders[i] = fmt.Sprintf("$%d", i+2)
	}
	rows, err := r.db.QueryContext(ctx, fmt.Sprintf(`SELECT DISTINCT ON (app_id) %s FROM app_deploy_events
		WHERE ($1 = '' OR tenant_id = $1) AND app_id IN (%s)
		ORDER BY app_id, created_at DESC`, deployEventColumns, strings.Join(placeholders, ",")), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		e, err := scanDeployEvent(rows)
		if err != nil {
			return nil, err
		}
		out[e.AppID] = e
	}
	return out, rows.Err()
}

// CountDeploys counts what the feed calls deploys, including those of apps
// deleted since. Settings changes and scaling aren't deploys.
func (r *DeployEventRepository) CountDeploys(ctx context.Context, tenantID, cloudSpaceID string, from, to time.Time) (int, error) {
	summary, err := r.Summarize(ctx, ports.DeployEventFilter{TenantID: tenantID, CloudSpaceID: cloudSpaceID, Since: from, Until: to})
	return summary.Deploys, err
}
