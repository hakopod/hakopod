package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hakopod/hakopod/internal/actions"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ActionsSlot reads one slot for the VM runtime, which is addressed by slot ID.
func (s *Store) ActionsSlot(ctx context.Context, id string) (*ActionsSlot, error) {
	v, err := scanActionsSlot(s.Pool.QueryRow(ctx, `SELECT `+actionsSlotColumns+` FROM actions_slots WHERE id=$1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// ActionsVMSlot is a slot as the reaper sees it, with its pool's state.
type ActionsVMSlot struct {
	ActionsSlot
	PoolRemoved bool
}

// ActionsVMSlots returns the recorded slots among ids, keyed by slot ID.
func (s *Store) ActionsVMSlots(ctx context.Context, ids []string) (map[string]ActionsVMSlot, error) {
	out := map[string]ActionsVMSlot{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.Pool.Query(ctx, `SELECT v.`+strings.ReplaceAll(actionsSlotColumns, ",", ",v.")+`,p.removed FROM actions_slots v JOIN actions_pools p USING(application_id,service) WHERE v.id=ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item ActionsVMSlot
		if item.ActionsSlot, err = scanActionsSlot(rows, &item.PoolRemoved); err != nil {
			return nil, err
		}
		out[item.ID] = item
	}
	return out, rows.Err()
}

// SaveActionsVMConfig keeps the sealed single-job configuration on the slot
// until its instance is launched. A repeated save keeps the first one.
func (s *Store) SaveActionsVMConfig(ctx context.Context, id string, sealed []byte) error {
	if len(sealed) < 28 || len(sealed) > actions.MaxSealedRegistrationBytes {
		return ErrInput
	}
	_, err := s.Pool.Exec(ctx, `UPDATE actions_slots SET encrypted_registration=COALESCE(encrypted_registration,$2) WHERE id=$1 AND instance_id=''`, id, sealed)
	return err
}

// ActionsCapacityInUse counts slots holding a place under a capacity's
// max_instances: reserved before launch and released when the slot is deleted.
func (s *Store) ActionsCapacityInUse(ctx context.Context, capacity string) (int64, error) {
	var n int64
	err := s.Pool.QueryRow(ctx, `SELECT count(*) FROM actions_slots WHERE config->'actions'->>'capacity'=$1 AND instance_reserved_at IS NOT NULL`, capacity).Scan(&n)
	return n, err
}

// ReserveActionsInstance takes a place under max_instances for one slot. The
// count and the reservation serialize per capacity, so concurrent pools cannot
// overshoot the ceiling. An already reserved slot keeps its place.
func (s *Store) ReserveActionsInstance(ctx context.Context, slot, capacity string, max int64) (bool, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('actions-capacity:'||$1,0))`, capacity); err != nil {
		return false, err
	}
	var reserved bool
	var used int64
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM actions_slots WHERE id=$1 AND instance_reserved_at IS NOT NULL),
 (SELECT count(*) FROM actions_slots WHERE config->'actions'->>'capacity'=$2 AND instance_reserved_at IS NOT NULL)`, slot, capacity).Scan(&reserved, &used); err != nil {
		return false, err
	}
	if reserved {
		return true, nil
	}
	if used >= max {
		return false, nil
	}
	result, err := tx.Exec(ctx, `UPDATE actions_slots SET instance_reserved_at=now() WHERE id=$1 AND config->'actions'->>'capacity'=$2`, slot, capacity)
	if err != nil || result.RowsAffected() != 1 {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// RecordActionsInstance records the launched instance and drops the sealed
// configuration, which now lives only in the instance's user data. source is
// cold or standby; an adopted instance keeps the recorded source. A launch the
// cloud answered gets its usage row in the same statement. An adopted instance
// may still be waiting for room: the sweep counts it once it runs.
func (s *Store) RecordActionsInstance(ctx context.Context, slot, instanceID, instanceType, lifecycle, source string) error {
	query := `UPDATE actions_slots SET instance_id=$2,instance_type=$3,instance_lifecycle=$4,encrypted_registration=NULL,
 instance_source=CASE WHEN $5='' THEN instance_source ELSE $5 END WHERE id=$1`
	if source != "" {
		query = "WITH slot AS (" + query + " RETURNING *)" + startActionsVMUsage
	}
	_, err := s.Pool.Exec(ctx, query, slot, instanceID, instanceType, lifecycle, source)
	return err
}

// ClaimActionsStandby records a standby as the slot's instance before it is
// started. It returns false when another slot claimed that standby first.
// The reservation time becomes the claim time, which the phase reads.
func (s *Store) ClaimActionsStandby(ctx context.Context, slot, instanceID, instanceType string) (bool, error) {
	result, err := s.Pool.Exec(ctx, `WITH slot AS (UPDATE actions_slots SET instance_id=$2,instance_type=$3,instance_lifecycle='on-demand',encrypted_registration=NULL,instance_source='standby',
 instance_reserved_at=now() WHERE id=$1 AND instance_id='' RETURNING *)`+startActionsVMUsage, slot, instanceID, instanceType)
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return false, nil
	}
	return err == nil && result.RowsAffected() == 1, err
}

// ActionsCapacityImage is a capacity's hakopod-minimal image. ImageID is the
// image launches use; a rebuild keeps it until BuildingImageID is available.
type ActionsCapacityImage struct {
	Capacity        string    `json:"capacity"`
	State           string    `json:"state"`
	BuilderID       string    `json:"builder_id,omitempty"`
	BuildingImageID string    `json:"building_image_id,omitempty"`
	ImageID         string    `json:"image_id,omitempty"`
	Message         string    `json:"message,omitempty"`
	RequestedAt     time.Time `json:"requested_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

func (s *Store) ActionsCapacityImages(ctx context.Context) (map[string]ActionsCapacityImage, error) {
	rows, err := s.Pool.Query(ctx, `SELECT capacity,state,builder_id,building_image_id,image_id,message,requested_at,updated_at FROM actions_capacity_images`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]ActionsCapacityImage{}
	for rows.Next() {
		var v ActionsCapacityImage
		if err = rows.Scan(&v.Capacity, &v.State, &v.BuilderID, &v.BuildingImageID, &v.ImageID, &v.Message, &v.RequestedAt, &v.UpdatedAt); err != nil {
			return nil, err
		}
		out[v.Capacity] = v
	}
	return out, rows.Err()
}

// RequestActionsImageBuild starts a hakopod-minimal build for a capacity. A
// build already running is a conflict. The Actions worker does the work.
func (s *Store) RequestActionsImageBuild(ctx context.Context, p Principal, capacity string) error {
	result, err := s.Pool.Exec(ctx, `INSERT INTO actions_capacity_images(capacity,state) VALUES($1,'building')
 ON CONFLICT(capacity) DO UPDATE SET state='building',builder_id='',building_image_id='',message='',requested_at=now(),updated_at=now()
 WHERE actions_capacity_images.state<>'building'`, capacity)
	if err != nil {
		return err
	}
	if result.RowsAffected() == 0 {
		return fmt.Errorf("%w: an image for capacity %q is already being built", ErrConflict, capacity)
	}
	_, err = s.Pool.Exec(ctx, "INSERT INTO audit_events(identity_id,key_id,action,resource,metadata) VALUES($1,$2,'settings.actions_capacity.build_image','installation',$3)", p.ID, p.KeyID, JSON(map[string]string{"capacity": capacity}))
	return err
}

// SaveActionsCapacityImage records a build's progress.
func (s *Store) SaveActionsCapacityImage(ctx context.Context, v ActionsCapacityImage) error {
	if len(v.Message) > 512 {
		v.Message = v.Message[:512]
	}
	_, err := s.Pool.Exec(ctx, `UPDATE actions_capacity_images SET state=$2,builder_id=$3,building_image_id=$4,image_id=$5,message=$6,updated_at=now() WHERE capacity=$1`,
		v.Capacity, v.State, v.BuilderID, v.BuildingImageID, v.ImageID, v.Message)
	return err
}

// TakeActionsOnDemandLaunch spends one on-demand launch granted by a rerun.
// ponytail: the grant is spent even if the launch then fails; a lost grant
// only means one rerun may land on spot again.
func (s *Store) TakeActionsOnDemandLaunch(ctx context.Context, application, service string) (bool, error) {
	result, err := s.Pool.Exec(ctx, `UPDATE actions_pools SET on_demand_launches=on_demand_launches-1 WHERE application_id=$1 AND service=$2 AND on_demand_launches>0`, application, service)
	return err == nil && result.RowsAffected() == 1, err
}
