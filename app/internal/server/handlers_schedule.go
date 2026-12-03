package server

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"gyomu/app/internal/biz"
	"gyomu/app/internal/bizlink"
	"gyomu/app/internal/board"
	"gyomu/app/internal/httpx"
	"gyomu/app/internal/modules"
	"gyomu/app/internal/rbac"
	"gyomu/app/internal/schedule"
	"gyomu/app/internal/trash"
)

// ---------------------------------------------------------------------------
// 予定
// ---------------------------------------------------------------------------

// scheduleViewer は、ログイン中の人を予定を見る人にする。任されている予定の代理は、毎回の要求で DB から確かめる
// （取り消し・期限切れ・無効にしたユーザーは、ログイン中でも次の操作から効かない）。
func (s *Server) scheduleViewer(r *http.Request) (schedule.Viewer, error) {
	p := principalFrom(r.Context())
	v := schedule.Viewer{UserID: p.UserID, EmployeeID: p.EmployeeID, Manager: p.Has(rbac.PermScheduleManage)}
	grants, err := s.schedule.Grants(r.Context(), p.UserID,
		schedule.Ability{Read: p.Has(rbac.PermScheduleRead), Create: p.Has(rbac.PermScheduleCreate)})
	v.Delegated = grants
	return v, err
}

func queryInt64(r *http.Request, name string) int64 {
	v, err := strconv.ParseInt(r.URL.Query().Get(name), 10, 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}

// handleListEvents は予定を返す。条件が無ければ本人に関係する予定。
func (s *Server) handleListEvents(w http.ResponseWriter, r *http.Request) error {
	p := principalFrom(r.Context())
	f := schedule.Filter{
		From: dateParam(r, "from"), To: dateParam(r, "to"),
		EmployeeID: queryInt64(r, "employee_id"), DepartmentID: queryInt64(r, "department_id"),
		RoomID: queryInt64(r, "room_id"), RoomsOnly: r.URL.Query().Get("rooms") == "1",
		VehicleID: queryInt64(r, "vehicle_id"), VehiclesOnly: r.URL.Query().Get("vehicles") == "1",
	}
	if f.VehicleID > 0 || f.VehiclesOnly {
		if !p.Has(rbac.PermVehicleRead) {
			return httpx.Forbidden("車両を見る権限がありません。")
		}
		if err := s.requireModule(r.Context(), modules.Vehicle); err != nil {
			return err
		}
	}
	if r.URL.Query().Get("all") != "1" && f.EmployeeID == 0 && f.DepartmentID == 0 && f.RoomID == 0 && !f.RoomsOnly &&
		f.VehicleID == 0 && !f.VehiclesOnly && p.EmployeeID != nil {
		f.EmployeeID = *p.EmployeeID
	}
	v, err := s.scheduleViewer(r)
	if err != nil {
		return err
	}
	// わたしの予定に、代理を任せてくれた人の予定も出す（?delegated=1。いま効いている代理だけ）
	if r.URL.Query().Get("delegated") == "1" && p.EmployeeID != nil && f.EmployeeID == *p.EmployeeID {
		for _, g := range schedule.GrantList(v.Delegated) {
			f.AlsoEmployees = append(f.AlsoEmployees, g.OwnerEmployeeID)
		}
	}
	list, err := s.schedule.Events(r.Context(), v, f)
	if err != nil {
		return err
	}
	// 承認された休暇は、予定とは別の欄（leave）で返す（scheduleLeave）
	onLeave, err := s.scheduleLeave(r, f)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "filter": f, "leave": onLeave})
	return nil
}

func (s *Server) handleGetEvent(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	v, err := s.scheduleViewer(r)
	if err != nil {
		return err
	}
	// くり返しの予定は ?date=YYYY-MM-DD でその日の回を返す（無ければ最初の回の日時と決まり）
	var e *schedule.Event
	if date := dateParam(r, "date"); date != "" {
		e, err = s.schedule.Occurrence(r.Context(), v, id, date)
	} else {
		e, err = s.schedule.Event(r.Context(), v, id)
	}
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, e)
	return nil
}

// repeatReq はくり返しの決まりの入力（毎日・毎週・毎月、間隔、終わり）。
type repeatReq struct {
	Freq     string `json:"freq"`
	Interval int    `json:"interval"`
	Weekdays []int  `json:"weekdays"`
	Until    string `json:"until"`
	Count    int    `json:"count"`
}

type eventReq struct {
	Title           string `json:"title"`
	StartDate       string `json:"start_date"`
	StartTime       string `json:"start_time"`
	EndDate         string `json:"end_date"`
	EndTime         string `json:"end_time"`
	AllDay          bool   `json:"all_day"`
	Scope           string `json:"scope"`
	OwnerEmployeeID *int64 `json:"owner_employee_id"`
	DepartmentID    *int64 `json:"department_id"`
	RoomID          *int64 `json:"room_id"`
	VehicleID       *int64 `json:"vehicle_id"`
	Location        string `json:"location"`
	Note            string `json:"note"`
	IsPrivate       bool   `json:"is_private"`
	// DeadlineEnabled は「期限通知にも登録」（連携。使わない設定なら、口の側で落とす）
	DeadlineEnabled bool    `json:"deadline_enabled"`
	Attendees       []int64 `json:"attendees"`
	Version         int     `json:"version"`
	// くり返し（省略すれば、これまでどおりくり返さない予定）
	Repeat *repeatReq `json:"repeat"`
	// Apply はくり返しの予定を変える範囲（this / following / all）、OccurrenceDate は this・following の回の日付
	Apply          string `json:"apply"`
	OccurrenceDate string `json:"occurrence_date"`
	// RequestKey は登録の送信の識別子（押し直しで二重に登録しない。変更では使わない）
	RequestKey string `json:"request_key"`
}

// checkEventScope は、区分・持ち主・部屋の予約について権限を確かめる。
//
//   - 全社の予定は、予定を管理する権限（schedule.event:manage）が必要
//   - 部署の予定は、自分の部署なら作れる（ほかの部署は管理する権限が必要）
//   - ほかの人の個人の予定は、予定を管理する人か、その人から「作る・変える」以上で予定を任された人だけ
//     （代理はここと、保存の中の確かめ〈schedule.Viewer.checkOwner〉の両方で確かめる）
//   - 部屋の予約は、部屋を予約する権限と「会議室・応接室管理」の機能が必要
func (s *Server) checkEventScope(r *http.Request, req eventReq, v schedule.Viewer) error {
	ctx := r.Context()
	p := principalFrom(ctx)
	manage := p.Has(rbac.PermScheduleManage)
	switch req.Scope {
	case schedule.ScopeCompany:
		if !manage {
			return httpx.Forbidden("全社の予定を登録する権限がありません。")
		}
	case schedule.ScopeDepartment:
		own := req.DepartmentID != nil && p.DepartmentID != nil && *req.DepartmentID == *p.DepartmentID
		if !manage && !own {
			return httpx.Forbidden("ほかの部署の予定を登録する権限がありません。")
		}
	default:
		if req.OwnerEmployeeID != nil && *req.OwnerEmployeeID != 0 && !v.MayCreateFor(*req.OwnerEmployeeID) {
			return &httpx.APIError{Status: http.StatusForbidden, Code: schedule.CodeNotDelegated,
				Message: "ほかの人の予定は入れられません（その人から予定を「作る・変える」以上で任されていません）。",
				Remedy:  "その人に予定の代理を頼んでください。"}
		}
	}
	if req.RoomID != nil && *req.RoomID != 0 {
		if !p.Has(rbac.PermRoomReserve) {
			return httpx.Forbidden("部屋を予約する権限がありません。")
		}
		if err := s.requireModule(ctx, modules.Room); err != nil {
			return err
		}
	}
	// 車の予約は、車を使う権限と「車両管理」の機能が必要
	if req.VehicleID != nil && *req.VehicleID != 0 {
		if !p.Has(rbac.PermVehicleUse) {
			return httpx.Forbidden("車を予約する権限がありません。")
		}
		if err := s.requireModule(ctx, modules.Vehicle); err != nil {
			return err
		}
	}
	return nil
}

// input は、要求を業務の入力へ写す。
//
// useDeadline が false（連携を使わない会社・相手の機能が無効）なら、
// **「期限通知にも登録」は落とす。**画面にチェックが無くても、口を直に叩かれたときに
// 勝手に期限が作られないようにするため。
func (req eventReq) input(id int64, useDeadline bool) schedule.EventInput {
	in := req.inputBase(id)
	in.DeadlineEnabled = useDeadline && req.DeadlineEnabled
	return in
}

func (req eventReq) inputBase(id int64) schedule.EventInput {
	return schedule.EventInput{
		ID: id, Title: req.Title, StartDate: strings.TrimSpace(req.StartDate), StartTime: strings.TrimSpace(req.StartTime),
		EndDate: strings.TrimSpace(req.EndDate), EndTime: strings.TrimSpace(req.EndTime), AllDay: req.AllDay, Scope: req.Scope,
		OwnerEmployeeID: req.OwnerEmployeeID, DepartmentID: req.DepartmentID, RoomID: req.RoomID, VehicleID: req.VehicleID,
		Location: req.Location, Note: req.Note, IsPrivate: req.IsPrivate, Attendees: req.Attendees, Version: req.Version,
		Apply: strings.TrimSpace(req.Apply), OccurrenceDate: strings.TrimSpace(req.OccurrenceDate),
		Repeat: req.Repeat.input(), RequestKey: req.RequestKey,
	}
}

func (r *repeatReq) input() *schedule.Repeat {
	if r == nil {
		return nil
	}
	return &schedule.Repeat{Freq: r.Freq, Interval: r.Interval, Weekdays: r.Weekdays, Until: strings.TrimSpace(r.Until), Count: r.Count}
}

// scheduleError は、予定の操作のエラーを画面に返す形にする。
//   - 権限が無い・任されていない操作（schedule.AccessError）は 403（種類は not_editable・not_delegated）
//   - くり返しの予約の重なり（重なる回の一覧つき）は 409。一覧は fields の conflict_01〜 に入れる（番号の順に並ぶ）
func scheduleError(err error) error {
	var ae *schedule.AccessError
	if errors.As(err, &ae) {
		return &httpx.APIError{Status: http.StatusForbidden, Code: ae.Code, Message: ae.Message, Remedy: ae.Remedy}
	}
	ce, ok := err.(*schedule.ConflictError)
	if !ok {
		return err
	}
	e := &httpx.APIError{Status: http.StatusConflict, Code: ce.Code, Message: ce.Message, Remedy: ce.Remedy}
	for i, d := range ce.Details {
		n := strconv.Itoa(i + 1)
		if len(n) < 2 {
			n = "0" + n
		}
		e.WithField("conflict_"+n, d)
	}
	return e
}

func (s *Server) handleSaveEvent(w http.ResponseWriter, r *http.Request) error {
	var id int64
	if r.PathValue("id") != "" {
		v, err := pathID(r, "id")
		if err != nil {
			return err
		}
		id = v
	}
	var req eventReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	v, err := s.scheduleViewer(r)
	if err != nil {
		return err
	}
	if err := s.checkEventScope(r, req, v); err != nil {
		return err
	}
	res, err := s.schedule.Save(r.Context(), v, req.input(id, s.integrationUse(r, bizlink.ScheduleDeadline)), bizActor(r))
	if err != nil {
		return scheduleError(err)
	}
	status := http.StatusOK
	msg := "予定を変更しました。"
	if id == 0 {
		status, msg = http.StatusCreated, "予定を登録しました。"
	}
	if res.Message != "" {
		msg = res.Message
	}
	httpx.WriteJSON(w, status, createdBody(r.Context(), map[string]any{"id": res.ID, "warnings": res.Warnings, "message": msg, "occurrences": res.Occurrences}))
	return nil
}

// handleDeleteEvent は予定を取り消す。くり返しの予定は ?apply=this|following|all と ?date=YYYY-MM-DD（this・following の回）で範囲を選ぶ。
func (s *Server) handleDeleteEvent(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	// 予定だけ・くり返しのすべては、ごみ箱へ（「この予定だけ」「これ以降」は、くり返しの変更として扱う。handlers_trash.go）。
	// 代理の権限・非公開の予定の決まり・参加者へのお知らせは、取り消しの処理（schedule.DeleteScoped）の中で守る
	return s.trashDelete(w, r, trash.KindScheduleEvent, id)
}

// handleSchedulePeople は参加者に選べる社員（氏名・部署・ログイン ID・選べるか）と部署、
// 予定を任されている人（「誰の予定」に出す）を返す。
func (s *Server) handleSchedulePeople(w http.ResponseWriter, r *http.Request) error {
	people, err := s.schedule.People(r.Context())
	if err != nil {
		return err
	}
	v, err := s.scheduleViewer(r)
	if err != nil {
		return err
	}
	rows, err := s.db.Read().QueryContext(r.Context(), `SELECT id, name FROM department WHERE deleted_at IS NULL ORDER BY sort_order, id`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	type dept struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	depts := []dept{}
	for rows.Next() {
		var d dept
		if err := rows.Scan(&d.ID, &d.Name); err != nil {
			return err
		}
		depts = append(depts, d)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	p := principalFrom(r.Context())
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"people": people, "departments": depts,
		"self_employee_id": p.EmployeeID, "self_department_id": p.DepartmentID,
		"can_manage": p.Has(rbac.PermScheduleManage), "can_reserve": p.Has(rbac.PermRoomReserve),
		// 予定を任されている人（いま効いている代理。「作る・変える」以上なら、その人の予定を入れられる）
		"delegations": schedule.GrantList(v.Delegated),
		// 自分の予定をほかの人に任せられる（社員名簿とひも付いている人）
		"can_delegate": p.EmployeeID != nil,
	})
	return nil
}

// ---------------------------------------------------------------------------
// 部屋
// ---------------------------------------------------------------------------

func (s *Server) handleListRooms(w http.ResponseWriter, r *http.Request) error {
	all := r.URL.Query().Get("all") == "1" && principalFrom(r.Context()).Has(rbac.PermRoomManage)
	list, err := s.schedule.Rooms(r.Context(), all)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "can_manage": principalFrom(r.Context()).Has(rbac.PermRoomManage)})
	return nil
}

func (s *Server) handleSaveRoom(w http.ResponseWriter, r *http.Request) error {
	var id int64
	if r.PathValue("id") != "" {
		v, err := pathID(r, "id")
		if err != nil {
			return err
		}
		id = v
	}
	var req schedule.Room
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	req.ID = id
	if id == 0 {
		req.IsActive = true
	}
	newID, err := s.schedule.SaveRoom(r.Context(), req, bizActor(r))
	if err != nil {
		return err
	}
	status := http.StatusOK
	if id == 0 {
		status = http.StatusCreated
	}
	httpx.WriteJSON(w, status, createdBody(r.Context(), map[string]any{"id": newID, "message": "部屋を保存しました。"}))
	return nil
}

func (s *Server) handleDeleteRoom(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindRoom, id)
}

// ---------------------------------------------------------------------------
// 掲示板
// ---------------------------------------------------------------------------

func (s *Server) boardViewer(r *http.Request) board.Viewer {
	p := principalFrom(r.Context())
	return board.Viewer{UserID: p.UserID, DepartmentID: p.DepartmentID, Manager: p.Has(rbac.PermBoardManage)}
}

func (s *Server) handleListPosts(w http.ResponseWriter, r *http.Request) error {
	pg := readPage(r)
	list, total, err := s.board.List(r.Context(), s.boardViewer(r), board.Filter{
		Category: r.URL.Query().Get("category"), UnreadOnly: r.URL.Query().Get("unread") == "1",
		IncludeExpired: r.URL.Query().Get("expired") == "1", Limit: pg.limit(), Offset: pg.offset(),
	})
	if err != nil {
		return err
	}
	writePage(w, list, total, pg)
	return nil
}

func (s *Server) handleGetPost(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	post, err := s.board.Get(r.Context(), s.boardViewer(r), id)
	if err != nil {
		return err
	}
	appr, _ := s.approval.Current(r.Context(), board.TargetPost, id)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"post": post, "approval": appr})
	return nil
}

func (s *Server) handlePostReaders(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	list, err := s.board.Readers(r.Context(), s.boardViewer(r), id)
	if err != nil {
		return err
	}
	read := 0
	for _, x := range list {
		if x.ReadAt != "" {
			read++
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": list, "read": read, "total": len(list)})
	return nil
}

type postReq struct {
	Title        string `json:"title"`
	Body         string `json:"body"`
	Category     string `json:"category"`
	DepartmentID *int64 `json:"department_id"`
	Pinned       bool   `json:"pinned"`
	ExpiresOn    string `json:"expires_on"`
	Version      int    `json:"version"`
	RequestKey   string `json:"request_key"`
}

func (s *Server) handleSavePost(w http.ResponseWriter, r *http.Request) error {
	var id int64
	if r.PathValue("id") != "" {
		v, err := pathID(r, "id")
		if err != nil {
			return err
		}
		id = v
	}
	var req postReq
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	res, err := s.board.Save(r.Context(), s.boardViewer(r), board.PostInput{
		ID: id, Title: req.Title, Body: req.Body, Category: req.Category, DepartmentID: req.DepartmentID,
		Pinned: req.Pinned, ExpiresOn: strings.TrimSpace(req.ExpiresOn), Version: req.Version, RequestKey: req.RequestKey,
	}, bizActor(r))
	if err != nil {
		return err
	}
	status := http.StatusOK
	if id == 0 {
		status = http.StatusCreated
	}
	httpx.WriteJSON(w, status, res)
	return nil
}

func (s *Server) handleDeletePost(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	return s.trashDelete(w, r, trash.KindBoardPost, id)
}

// boardAndScheduleDashboard は、ホーム画面に出す掲示板の未読と今日の予定を返す。
func (s *Server) boardAndScheduleDashboard(r *http.Request, enabled map[string]bool) map[string]any {
	ctx := r.Context()
	p := principalFrom(ctx)
	out := map[string]any{}
	if enabled[modules.Board] && p.Has(rbac.PermBoardRead) {
		v := s.boardViewer(r)
		if n, err := s.board.UnreadCount(ctx, v); err == nil {
			out["board_unread"] = n
		}
		if list, _, err := s.board.List(ctx, v, board.Filter{Limit: 3}); err == nil {
			out["board_latest"] = list
		}
	}
	if enabled[modules.Schedule] && p.Has(rbac.PermScheduleRead) && p.EmployeeID != nil {
		today := todayDate()
		if v, err := s.scheduleViewer(r); err == nil {
			if list, err := s.schedule.Events(ctx, v, schedule.Filter{From: today, To: today, EmployeeID: *p.EmployeeID}); err == nil {
				out["schedule_today"] = list
			}
		}
	}
	return out
}

var _ = biz.Actor{}
