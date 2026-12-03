package server

import (
	"gyomu/app/internal/approval"
	"gyomu/app/internal/claim"
	"gyomu/app/internal/cost"
	"gyomu/app/internal/deadline"
	"gyomu/app/internal/equipment"
	"gyomu/app/internal/expense"
	"gyomu/app/internal/inventory"
	"gyomu/app/internal/project"
	"gyomu/app/internal/store"
	"gyomu/app/internal/vehicle"
)

// opsServices は Phase 4（ものづくりと管理）の業務の窓口。
// 棚卸の調整・経費の承認結果を受け取る口は、それぞれの NewService で登録される。
// 期限の連携元（車検・点検・納期・入金予定日・クレーム・工程）は、各パッケージの init で登録される。
type opsServices struct {
	project   *project.Service
	inventory *inventory.Service
	cost      *cost.Service
	expense   *expense.Service
	equipment *equipment.Service
	vehicle   *vehicle.Service
	claim     *claim.Service
	deadline  *deadline.Service
}

func newOpsServices(db *store.DB, engine *approval.Engine) opsServices {
	return opsServices{
		project:   project.NewService(db),
		inventory: inventory.NewService(db, engine),
		cost:      cost.NewService(db),
		expense:   expense.NewService(db, engine),
		equipment: equipment.NewService(db),
		vehicle:   vehicle.NewService(db),
		claim:     claim.NewService(db),
		deadline:  deadline.NewService(db),
	}
}
