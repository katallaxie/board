package sqlite

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	board "github.com/vercel/board/go-board"
)

func (b *Backend) CreateTask(ctx context.Context, caller board.Caller, request board.CreateTaskRequest) (board.TaskResult, error) {
	var result board.TaskResult
	err := b.tx(ctx, func(tx *sql.Tx) error {
		var root board.Message
		if request.Re == nil {
			posted, err := b.postTx(ctx, tx, caller, board.PostRequest{Channel:request.Channel, Text:request.Text, Labels:request.Labels, Attachments:request.Attachments, NoSync:request.NoSync, ID:request.ID})
			if err != nil { return err }
			root=posted
		} else {
			var err error
			root,_,err=b.loadMessage(ctx,tx,*request.Re)
			if err!=nil{return err}
			if root.Re!=nil { root,_,err=b.loadMessage(ctx,tx,*root.Re);if err!=nil{return err} }
			var exists int
			err=tx.QueryRowContext(ctx,`SELECT 1 FROM tasks WHERE id=?`,root.ID).Scan(&exists)
			if err==nil{return conflict("already_a_task","thread is already a task")}
			if !errors.Is(err,sql.ErrNoRows){return err}
		}
		for _,need:=range request.Needs {
			var state string
			if err:=tx.QueryRowContext(ctx,`SELECT state FROM tasks WHERE id=?`,need).Scan(&state);err!=nil{return badRequest("invalid_needs","task prerequisite is invalid")}
			if state==string(board.TaskCanceled){return badRequest("invalid_needs","canceled task cannot be a prerequisite")}
		}
		state:=board.TaskReady
		if len(request.Needs)>0 { state=board.TaskWaiting }
		if root.Labels==nil {root.Labels=map[string]string{}}
		root.Labels["board.task"]=string(state)
		actor:=caller.Identity.Actor.ID;if actor==""{actor=caller.Identity.Principal.ID}
		owner:=caller.Identity.Principal.ID
		if owner==""{owner="board:client"}
		needs,_:=json.Marshal(request.Needs)
		_,err:=tx.ExecContext(ctx,`INSERT INTO tasks(id,state,owner,actor,assigned_to,needs,epoch) VALUES(?,?,?,?,?,?,0)`,root.ID,state,owner,actor,nullableStringPtr(request.For),needs)
		if err!=nil{return err}
		root.Task=&board.Task{State:state,Owner:owner,By:actor,For:request.For,Needs:append([]string{},request.Needs...)}
		root.Version++
		if _,err:=tx.ExecContext(ctx,`UPDATE messages SET data=? WHERE id=?`,mustMarshal(root),root.ID);err!=nil{return err}
		if err:=b.saveEventMessage(tx,"task.created",root,map[string]any{"id":root.ID,"needs":request.Needs,"for":request.For});err!=nil{return err}
		if state==board.TaskReady { if err:=b.saveEventMessage(tx,"task.ready",root,map[string]any{"id":root.ID});err!=nil{return err} }
		result.Task=root
		if request.Claim {
			claim,err:=b.claimTaskTx(ctx,tx,caller,root.ID,request.Lease)
			if err!=nil{return err}
			result.Task=claim.Task
			result.Claim=&claim.Claim
		}
		return nil
	})
	return result,err
}

func nullableStringPtr(value *string) any { if value==nil{return nil};return *value }
func mustMarshal(value any) []byte { data,_:=json.Marshal(value);return data }

func (b *Backend) CreateTasks(ctx context.Context, caller board.Caller, request board.CreateTasksRequest) ([]board.Message,error) {
	if len(request.Tasks)==0{return nil,badRequest("invalid_request","tasks cannot be empty")}
	if len(request.Tasks)>100{return nil,badRequest("batch_too_large","at most 100 tasks may be created at once")}
	var result []board.Message
	err:=b.tx(ctx,func(tx *sql.Tx)error{
		if request.ID!="" {
			rows,err:=tx.QueryContext(ctx,`SELECT data FROM messages WHERE client_id LIKE ? ORDER BY seq`,request.ID+":batch:%")
			if err!=nil{return err}
			for rows.Next(){var raw []byte;var msg board.Message;if err:=rows.Scan(&raw);err!=nil{rows.Close();return err};if err:=json.Unmarshal(raw,&msg);err!=nil{rows.Close();return err};result=append(result,msg)}
			if err:=rows.Err();err!=nil{rows.Close();return err};if err:=rows.Close();err!=nil{return err}
			if len(result)>0 {if len(result)!=len(request.Tasks){return conflict("duplicate_id","batch ID was used for a different request")};return nil}
		}
		keys:=map[string]string{}
		for _,task:=range request.Tasks {if task.Key!="" {if _,ok:=keys[task.Key];ok{return badRequest("invalid_needs","task key is repeated")};keys[task.Key]=""}}
		for index,task:=range request.Tasks {
			needs:=make([]string,0,len(task.Needs))
			for _,dep:=range task.Needs {if dep.Key!="" {id,ok:=keys[dep.Key];if !ok{return badRequest("invalid_needs","task key does not exist")};if id==""{return badRequest("invalid_needs","batch task cannot depend on a later task")};needs=append(needs,id)} else {needs=append(needs,dep.ID)}}
			id:="";if request.ID!=""{id=fmt.Sprintf("%s:batch:%03d",request.ID,index)}
			made,err:=b.postTx(ctx,tx,caller,board.PostRequest{Channel:request.Channel,Text:task.Text,Labels:task.Labels,Attachments:task.Attachments,NoSync:task.NoSync,ID:id})
			if err!=nil{return err}
			for _,need:=range needs {var state string;if err:=tx.QueryRowContext(ctx,`SELECT state FROM tasks WHERE id=?`,need).Scan(&state);err!=nil{return badRequest("invalid_needs","task prerequisite is invalid")};if state==string(board.TaskCanceled){return badRequest("invalid_needs","canceled task cannot be a prerequisite")}}
			state:=board.TaskReady;if len(needs)>0{state=board.TaskWaiting}
			if made.Labels==nil{made.Labels=map[string]string{}};made.Labels["board.task"]=string(state)
			actor:=caller.Identity.Actor.ID;if actor==""{actor=caller.Identity.Principal.ID};owner:=caller.Identity.Principal.ID;if owner==""{owner="board:client"}
			needsJSON,_:=json.Marshal(needs)
			_,err=tx.ExecContext(ctx,`INSERT INTO tasks(id,state,owner,actor,assigned_to,needs,epoch) VALUES(?,?,?,?,?,?,0)`,made.ID,state,owner,actor,nullableStringPtr(task.For),needsJSON);if err!=nil{return err}
			made.Task=&board.Task{State:state,Owner:owner,By:actor,For:task.For,Needs:append([]string{},needs...)}
			made.Version++
			if _,err:=tx.ExecContext(ctx,`UPDATE messages SET data=? WHERE id=?`,mustMarshal(made),made.ID);err!=nil{return err}
			if err:=b.saveEventMessage(tx,"task.created",made,map[string]any{"id":made.ID,"needs":needs});err!=nil{return err}
			if state==board.TaskReady {if err:=b.saveEventMessage(tx,"task.ready",made,map[string]any{"id":made.ID});err!=nil{return err}}
			result=append(result,made);if task.Key!=""{keys[task.Key]=made.ID}
		}
		return nil
	})
	return result,err
}

func (b *Backend) CreatedTasks(ctx context.Context, caller board.Caller, query board.CreatedTasksQuery) ([]board.Message,error) {
	if query.ID==""{return nil,badRequest("invalid_request","batch ID is required")}
	rows,err:=b.db.QueryContext(ctx,`SELECT data FROM messages WHERE client_id LIKE ? ORDER BY seq`,query.ID+":batch:%")
	if err!=nil{return nil,err};defer rows.Close()
	items:=[]board.Message{};for rows.Next(){var raw []byte;var item board.Message;if err:=rows.Scan(&raw);err!=nil{return nil,err};if err:=json.Unmarshal(raw,&item);err!=nil{return nil,err};items=append(items,item)}
	if len(items)==0{return nil,notFound("batch_not_found","batch not found")};return items,rows.Err()
}

func (b *Backend) claimTaskTx(ctx context.Context,tx *sql.Tx,caller board.Caller,id string,lease *int64)(board.ClaimResult,error){
	message,_,err:=b.loadMessage(ctx,tx,id);if err!=nil{return board.ClaimResult{},err}
	if !b.allowed(caller,board.PermissionLabel,message.Channel){return board.ClaimResult{},apiError(403,"forbidden","claim requires label permission")}
	var state,owner,assigned,claimUntil sql.NullString;var epoch int64
	err=tx.QueryRowContext(ctx,`SELECT state,owner,assigned_to,claim_until,epoch FROM tasks WHERE id=?`,id).Scan(&state,&owner,&assigned,&claimUntil,&epoch)
	if errors.Is(err,sql.ErrNoRows){return board.ClaimResult{},notFound("not_a_task","thread is not a task")};if err!=nil{return board.ClaimResult{},err}
	now:=b.now();if state.String==string(board.TaskCompleted)||state.String==string(board.TaskFailed)||state.String==string(board.TaskCanceled){return board.ClaimResult{},conflict("task_finished","task is finished")}
	if state.String==string(board.TaskWaiting){return board.ClaimResult{},conflict("task_waiting","task is waiting")};if state.String==string(board.TaskBlocked){return board.ClaimResult{},conflict("task_blocked","task is blocked")}
	if assigned.Valid&&assigned.String!=""&&assigned.String!=callerActor(caller){return board.ClaimResult{},conflict("task_assigned","task is assigned to another actor")}
	if state.String==string(board.TaskClaimed)&&claimUntil.Valid {
		until, parseErr := time.Parse(time.RFC3339Nano, claimUntil.String)
		if parseErr != nil { return board.ClaimResult{}, parseErr }
		if until.After(now) { return board.ClaimResult{}, conflict("task_claimed","task is already claimed") }
		if err := b.expireTaskTx(ctx, tx, id, epoch); err != nil { return board.ClaimResult{}, err }
	}
	seconds:=900;if lease!=nil{seconds=int(*lease)};if seconds<30{seconds=30};if seconds>3600{seconds=3600};until:=now.Add(time.Duration(seconds)*time.Second)
	tokenBytes:=make([]byte,32);if _,err:=rand.Read(tokenBytes);err!=nil{return board.ClaimResult{},err};token:=base64.RawURLEncoding.EncodeToString(tokenBytes);sum:=sha256.Sum256([]byte(token));hash:=hex.EncodeToString(sum[:])
	result,err:=tx.ExecContext(ctx,`UPDATE tasks SET state='claimed',epoch=epoch+1,claim_token_hash=?,claim_actor=?,claim_until=? WHERE id=? AND epoch=?`,hash,callerActor(caller),until.Format(time.RFC3339Nano),id,epoch);if err!=nil{return board.ClaimResult{},err};count,_:=result.RowsAffected();if count!=1{return board.ClaimResult{},conflict("task_claimed","task is already claimed")}
	updated,err:=b.updateTaskView(ctx,tx,id);if err!=nil{return board.ClaimResult{},err}
	if err:=b.saveEventMessage(tx,"task.claimed",updated,map[string]any{"id":id,"epoch":epoch+1,"until":until});err!=nil{return board.ClaimResult{},err}
	return board.ClaimResult{Task:updated,Claim:board.TaskClaim{Epoch:epoch+1,Token:token,Until:until}},nil
}

func callerActor(caller board.Caller)string{if caller.Identity.Actor.ID!=""{return caller.Identity.Actor.ID};return caller.Identity.Principal.ID}

func (b *Backend) ClaimTask(ctx context.Context,caller board.Caller,request board.ClaimTaskRequest)(board.ClaimResult,error){var result board.ClaimResult;err:=b.tx(ctx,func(tx *sql.Tx)error{var err error;result,err=b.claimTaskTx(ctx,tx,caller,request.ID,request.Lease);return err});return result,err}

func (b *Backend) ClaimReadyTask(ctx context.Context,caller board.Caller,request board.ClaimReadyTaskRequest)(board.OptionalClaimResult,error){
	var result board.OptionalClaimResult
	err:=b.tx(ctx,func(tx *sql.Tx)error{
		if err := b.expireDueTasksTx(ctx, tx); err != nil { return err }
		rows,err:=tx.QueryContext(ctx,`SELECT t.id FROM tasks t JOIN messages m ON m.id=t.id WHERE t.state IN ('ready','claimed') ORDER BY CASE WHEN t.assigned_to=? THEN 0 ELSE 1 END,m.seq`, callerActor(caller));if err!=nil{return err}
		ids:=[]string{};for rows.Next(){var id string;if err:=rows.Scan(&id);err!=nil{rows.Close();return err};ids=append(ids,id)};if err:=rows.Err();err!=nil{rows.Close();return err};if err:=rows.Close();err!=nil{return err}
		for _,id:=range ids {
			message,_,err:=b.loadMessage(ctx,tx,id);if err!=nil{return err}
			if !channelMatches(request.Channel,message.Channel){continue}
			ok:=true;for _,filter:=range request.Labels{if message.Labels[filter.Key]!=filter.Value{ok=false;break}};if !ok{continue}
			var owner,assigned string;_ = tx.QueryRowContext(ctx,`SELECT owner,COALESCE(assigned_to,'') FROM tasks WHERE id=?`,id).Scan(&owner,&assigned)
			if assigned!=""&&assigned!=callerActor(caller){continue}
			if assigned==""&&owner!=caller.Identity.Principal.ID&& !contains(request.From,owner){continue}
			claimed,err:=b.claimTaskTx(ctx,tx,caller,id,request.Lease);if err!=nil {var apiErr *board.Error;if errors.As(err,&apiErr)&&apiErr.Code=="task_claimed"{continue};return err}
			result=board.OptionalClaimResult{Task:&claimed.Task,Claim:&claimed.Claim};return nil
		}
		return nil
	})
	return result,err
}

func channelMatches(pattern,path string)bool{if pattern==""{return true};if strings.HasSuffix(pattern,"/"){return strings.HasPrefix(path,pattern)};return pattern==path}

func (b *Backend) checkClaim(ctx context.Context,tx *sql.Tx,request board.TaskTokenRequest)(board.Message,error){
	var state,hash,until sql.NullString;var epoch int64
	err:=tx.QueryRowContext(ctx,`SELECT state,claim_token_hash,claim_until,epoch FROM tasks WHERE id=?`,request.ID).Scan(&state,&hash,&until,&epoch)
	if errors.Is(err,sql.ErrNoRows){return board.Message{},notFound("not_a_task","thread is not a task")};if err!=nil{return board.Message{},err}
	candidate:=sha256.Sum256([]byte(request.Token));got:=hex.EncodeToString(candidate[:]);valid:=hash.Valid&&subtle.ConstantTimeCompare([]byte(got),[]byte(hash.String))==1
	if state.String!=string(board.TaskClaimed)||epoch!=request.Epoch||!valid{return board.Message{},conflict("claim_lost","task claim was lost")}
	if until.Valid {leaseEnd,_:=time.Parse(time.RFC3339Nano,until.String);if !leaseEnd.After(b.now()){return board.Message{},conflict("claim_lost","task claim expired")}}
	message, _, err := b.loadMessage(ctx, tx, request.ID)
	return message, err
}

func (b *Backend) RenewTask(ctx context.Context,caller board.Caller,request board.RenewTaskRequest)(board.RenewTaskResult,error){var result board.RenewTaskResult;err:=b.tx(ctx,func(tx *sql.Tx)error{message,err:=b.checkClaim(ctx,tx,request.TaskTokenRequest);if err!=nil{return err};seconds:=900;if request.Lease!=nil{seconds=int(*request.Lease)};if seconds<30{seconds=30};if seconds>3600{seconds=3600};until:=b.now().Add(time.Duration(seconds)*time.Second);if _,err:=tx.ExecContext(ctx,`UPDATE tasks SET claim_until=? WHERE id=? AND epoch=?`,until.Format(time.RFC3339Nano),request.ID,request.Epoch);err!=nil{return err};updated,err:=b.updateTaskView(ctx,tx,request.ID);if err!=nil{return err};if err:=b.saveEventMessage(tx,"task.renewed",updated,map[string]any{"id":request.ID,"epoch":request.Epoch,"until":until});err!=nil{return err};result=board.RenewTaskResult{Task:updated,Until:until.Format(time.RFC3339Nano)};_ = message;return nil});return result,err}

func (b *Backend) ReleaseTask(ctx context.Context,caller board.Caller,request board.TaskTokenRequest)(board.TaskResult,error){return b.finishClaim(ctx,caller,request,"release",nil)}
func (b *Backend) CompleteTask(ctx context.Context,caller board.Caller,request board.CompleteTaskRequest)(board.TaskResult,error){return b.finishClaim(ctx,caller,request.TaskTokenRequest,"complete",request.Result)}
func (b *Backend) FailTask(ctx context.Context,caller board.Caller,request board.FailTaskRequest)(board.TaskResult,error){reason:=request.Reason;return b.finishClaim(ctx,caller,request.TaskTokenRequest,"fail",&reason)}

func (b *Backend) finishClaim(ctx context.Context,caller board.Caller,request board.TaskTokenRequest,action string,note *string)(board.TaskResult,error){var result board.TaskResult;err:=b.tx(ctx,func(tx *sql.Tx)error{_,err:=b.checkClaim(ctx,tx,request);if err!=nil{return err};state:=string(board.TaskReady);if action=="complete"{state=string(board.TaskCompleted)};if action=="fail"{state=string(board.TaskFailed)};var reason any;var completed any;if action=="complete"{completed=nullableStringPtr(note)};if action=="fail"{reason=nullableStringPtr(note)};_,err=tx.ExecContext(ctx,`UPDATE tasks SET state=?,claim_token_hash=NULL,claim_actor=NULL,claim_until=NULL,result=?,reason=? WHERE id=? AND epoch=?`,state,completed,reason,request.ID,request.Epoch);if err!=nil{return err};typ:="task.released";if action=="complete"{typ="task.completed"};if action=="fail"{typ="task.failed"};updated,err:=b.updateTaskView(ctx,tx,request.ID);if err!=nil{return err};if err:=b.saveEventMessage(tx,typ,updated,map[string]any{"id":request.ID,"epoch":request.Epoch,"result":completed,"reason":reason});err!=nil{return err};if action=="complete"{if err:=b.readyDependents(ctx,tx,request.ID);err!=nil{return err}};message,_,err:=b.loadMessage(ctx,tx,request.ID);result.Task=message;return err});return result,err}

func (b *Backend) expireTaskTx(ctx context.Context, tx *sql.Tx, id string, epoch int64) error {
	result, err := tx.ExecContext(ctx, `UPDATE tasks SET state='ready',claim_token_hash=NULL,claim_actor=NULL,claim_until=NULL WHERE id=? AND state='claimed' AND epoch=?`, id, epoch)
	if err != nil { return err }
	changed, err := result.RowsAffected()
	if err != nil || changed == 0 { return err }
	message, err := b.updateTaskView(ctx, tx, id)
	if err != nil { return err }
	return b.saveEventMessage(tx, "task.expired", message, map[string]any{"id": id, "epoch": epoch})
}

func (b *Backend) expireDueTasksTx(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT id,epoch FROM tasks WHERE state='claimed' AND julianday(claim_until)<=julianday(?)`, b.now().Format(time.RFC3339Nano))
	if err != nil { return err }
	type due struct { id string; epoch int64 }
	var expired []due
	for rows.Next() { var item due; if err := rows.Scan(&item.id, &item.epoch); err != nil { rows.Close(); return err }; expired = append(expired, item) }
	if err := rows.Err(); err != nil { rows.Close(); return err }
	if err := rows.Close(); err != nil { return err }
	for _, item := range expired { if err := b.expireTaskTx(ctx, tx, item.id, item.epoch); err != nil { return err } }
	return nil
}

func (b *Backend) readyDependents(ctx context.Context,tx *sql.Tx,completed string)error{rows,err:=tx.QueryContext(ctx,`SELECT id,needs FROM tasks WHERE state='waiting'`);if err!=nil{return err};type pair struct{id string;needs []string};pending:=[]pair{};for rows.Next(){var id string;var raw []byte;if err:=rows.Scan(&id,&raw);err!=nil{rows.Close();return err};var needs []string;if err:=json.Unmarshal(raw,&needs);err!=nil{rows.Close();return err};if contains(needs,completed){pending=append(pending,pair{id,needs})}};rows.Close();for _,item:=range pending{ready:=true;for _,need:=range item.needs{var state string;if err:=tx.QueryRowContext(ctx,`SELECT state FROM tasks WHERE id=?`,need).Scan(&state);err!=nil||state!=string(board.TaskCompleted){ready=false;break}};if ready{if _,err:=tx.ExecContext(ctx,`UPDATE tasks SET state='ready' WHERE id=?`,item.id);err!=nil{return err};message,err:=b.updateTaskView(ctx,tx,item.id);if err!=nil{return err};if err:=b.saveEventMessage(tx,"task.ready",message,map[string]any{"id":item.id});err!=nil{return err}}};return nil}

func (b *Backend) Tasks(ctx context.Context, caller board.Caller, query board.TaskQuery) (board.TasksResult, error) {
	err := b.tx(ctx, func(tx *sql.Tx) error { return b.expireDueTasksTx(ctx, tx) })
	if err != nil { return board.TasksResult{}, err }
	rows, err := b.db.QueryContext(ctx, `SELECT data FROM messages WHERE id IN (SELECT id FROM tasks) ORDER BY seq`)
	if err != nil { return board.TasksResult{}, err }
	messages := []board.Message{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil { rows.Close(); return board.TasksResult{}, err }
		var message board.Message
		if err := json.Unmarshal(raw, &message); err != nil { rows.Close(); return board.TasksResult{}, err }
		if message.Task == nil || !matches(message, query.Filter) { continue }
		if query.State != "" && query.State != "all" && query.State != "open" && string(message.Task.State) != query.State { continue }
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil { rows.Close(); return board.TasksResult{}, err }
	if err := rows.Close(); err != nil { return board.TasksResult{}, err }
	result := board.TasksResult{Tasks: []board.ThreadSummary{}}
	for _, message := range messages {
		thread, err := b.thread(ctx, b.db, board.ThreadQuery{ID: message.ID})
		if err != nil { return result, err }
		var last *board.Message
		if len(thread.Replies) > 0 { copy := thread.Replies[len(thread.Replies)-1]; last = &copy }
		result.Tasks = append(result.Tasks, board.ThreadSummary{Message: message, Replies: len(thread.Replies), Last: last})
	}
	result.Cursor, err = b.cursor(ctx)
	return result, err
}

func (b *Backend) ensureTaskOwner(ctx context.Context,tx *sql.Tx,caller board.Caller,id string)error{var owner,actor,channel string;err:=tx.QueryRowContext(ctx,`SELECT t.owner,t.actor,m.channel FROM tasks t JOIN messages m ON m.id=t.id WHERE t.id=?`,id).Scan(&owner,&actor,&channel);if errors.Is(err,sql.ErrNoRows){return notFound("not_a_task","thread is not a task")};if err!=nil{return err};if owner!=caller.Identity.Principal.ID&& !b.allowed(caller,board.PermissionManage,channel){return apiError(403,"task_not_owned","task is not owned by caller")};if caller.Identity.Actor.ID!=""&&caller.Identity.Actor.ID!=actor&&owner==caller.Identity.Principal.ID{return apiError(403,"task_not_owned","task belongs to another profile")};return nil}

func (b *Backend) BlockTask(ctx context.Context,caller board.Caller,request board.BlockTaskRequest)(board.TaskResult,error){var result board.TaskResult;err:=b.tx(ctx,func(tx *sql.Tx)error{var state,hash sql.NullString;var epoch int64;if err:=tx.QueryRowContext(ctx,`SELECT state,claim_token_hash,epoch FROM tasks WHERE id=?`,request.ID).Scan(&state,&hash,&epoch);err!=nil{return notFound("not_a_task","thread is not a task")};if state.String==string(board.TaskClaimed){if request.Epoch==nil||request.Token==nil{return conflict("task_claimed","claimed task must be blocked by its holder")};if _,err:=b.checkClaim(ctx,tx,board.TaskTokenRequest{ID:request.ID,Epoch:*request.Epoch,Token:*request.Token});err!=nil{return err}}else if err:=b.ensureTaskOwner(ctx,tx,caller,request.ID);err!=nil{return err};_,err:=tx.ExecContext(ctx,`UPDATE tasks SET state='blocked',blocked_kind=?,blocked_reason=?,claim_token_hash=NULL,claim_actor=NULL,claim_until=NULL WHERE id=?`,nullableStringPtr(request.Kind),request.Reason,request.ID);if err!=nil{return err};message,err:=b.updateTaskView(ctx,tx,request.ID);if err!=nil{return err};if err:=b.saveEventMessage(tx,"task.blocked",message,map[string]any{"id":request.ID,"kind":request.Kind,"reason":request.Reason});err!=nil{return err};result.Task=message;_ = hash;_ = epoch;return nil});return result,err}

func (b *Backend) UnblockTask(ctx context.Context,caller board.Caller,id string)(board.TaskResult,error){return b.moveTask(ctx,caller,id,"unblock","")}
func (b *Backend) ReopenTask(ctx context.Context,caller board.Caller,id string)(board.TaskResult,error){return b.moveTask(ctx,caller,id,"reopen","")}
func (b *Backend) CancelTask(ctx context.Context,caller board.Caller,request board.CancelTaskRequest)(board.TaskResult,error){return b.moveTask(ctx,caller,request.ID,"cancel",request.Reason)}

func (b *Backend) moveTask(ctx context.Context,caller board.Caller,id,action,note string)(board.TaskResult,error){var result board.TaskResult;err:=b.tx(ctx,func(tx *sql.Tx)error{if err:=b.ensureTaskOwner(ctx,tx,caller,id);err!=nil{return err};var state string;if err:=tx.QueryRowContext(ctx,`SELECT state FROM tasks WHERE id=?`,id).Scan(&state);err!=nil{return err};next:=state;typ:="task.unblocked";switch action{case "unblock":if state==string(board.TaskBlocked){next=string(board.TaskReady);typ="task.unblocked"}else{return nil};case "reopen":if state==string(board.TaskFailed){next=string(board.TaskReady);typ="task.reopened"}else{return nil};case "cancel":if state==string(board.TaskCompleted)||state==string(board.TaskCanceled){return conflict("task_finished","task is finished")};next=string(board.TaskCanceled);typ="task.canceled"};if _,err:=tx.ExecContext(ctx,`UPDATE tasks SET state=?,reason=?,blocked_kind=NULL,blocked_reason=NULL,claim_token_hash=NULL,claim_until=NULL,claim_actor=NULL WHERE id=?`,next,nullableString(note),id);err!=nil{return err};message,err:=b.updateTaskView(ctx,tx,id);if err!=nil{return err};if err:=b.saveEventMessage(tx,typ,message,map[string]any{"id":id,"reason":nullableString(note)});err!=nil{return err};result.Task=message;return nil});return result,err}

func (b *Backend) AssignTask(ctx context.Context,caller board.Caller,request board.AssignTaskRequest)(board.TaskResult,error){var result board.TaskResult;err:=b.tx(ctx,func(tx *sql.Tx)error{if err:=b.ensureTaskOwner(ctx,tx,caller,request.ID);err!=nil{return err};if _,err:=tx.ExecContext(ctx,`UPDATE tasks SET assigned_to=? WHERE id=?`,nullableStringPtr(request.For),request.ID);err!=nil{return err};message,err:=b.updateTaskView(ctx,tx,request.ID);if err!=nil{return err};if err:=b.saveEventMessage(tx,"task.assigned",message,map[string]any{"id":request.ID,"for":request.For});err!=nil{return err};result.Task=message;return nil});return result,err}

func (b *Backend) SetTaskNeeds(ctx context.Context,caller board.Caller,request board.NeedsTaskRequest)(board.TaskResult,error){var result board.TaskResult;err:=b.tx(ctx,func(tx *sql.Tx)error{if err:=b.ensureTaskOwner(ctx,tx,caller,request.ID);err!=nil{return err};var state string;if err:=tx.QueryRowContext(ctx,`SELECT state FROM tasks WHERE id=?`,request.ID).Scan(&state);err!=nil{return err};if state==string(board.TaskClaimed){return conflict("task_claimed","task is claimed")};if state==string(board.TaskCompleted)||state==string(board.TaskFailed)||state==string(board.TaskCanceled){return conflict("task_finished","task is finished")};for _,need:=range request.Needs{var prerequisite string;if err:=tx.QueryRowContext(ctx,`SELECT state FROM tasks WHERE id=?`,need).Scan(&prerequisite);err!=nil{return badRequest("invalid_needs","invalid task prerequisite")};if prerequisite==string(board.TaskCanceled){return badRequest("invalid_needs","canceled task cannot be a prerequisite")}};needs,_:=json.Marshal(request.Needs);next:=string(board.TaskReady);if len(request.Needs)>0{next=string(board.TaskWaiting)};if state==string(board.TaskBlocked){next=state};if _,err:=tx.ExecContext(ctx,`UPDATE tasks SET needs=?,state=? WHERE id=?`,needs,next,request.ID);err!=nil{return err};message,err:=b.updateTaskView(ctx,tx,request.ID);if err!=nil{return err};if err:=b.saveEventMessage(tx,"task.needs_changed",message,map[string]any{"id":request.ID,"needs":request.Needs});err!=nil{return err};result.Task=message;return nil});return result,err}

func (b *Backend) allowed(caller board.Caller,permission board.Permission,channel string)bool{if caller.Self!=""{return true};rules:=caller.Identity.Access.Can;if len(rules)==0{return true};for pattern,permissions:=range rules{if pattern!="*"&&pattern!=channel&&!(strings.HasSuffix(pattern,"/")&&strings.HasPrefix(channel,pattern)){continue};for _,candidate:=range permissions{if candidate==permission||candidate==board.PermissionManage{return true}}};return false}

var _ = subtle.ConstantTimeCompare
