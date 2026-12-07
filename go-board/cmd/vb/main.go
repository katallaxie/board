package main

import (

	"context"
	"encoding/json"
	"errors"

	"fmt"
	"io"
	"net"
	"net/http"
	"mime"

	"os"

	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	board "github.com/vercel/board/go-board"
	httpbackend "github.com/vercel/board/go-board/backend/http"
	"github.com/vercel/board/go-board/backend/sqlite"
	"github.com/vercel/board/go-board/httpapi"
	"tailscale.com/tsnet"
)

type options map[string][]string

var booleanOptions = map[string]bool{
	"all": true, "ready": true, "claim": true, "no-sync": true, "mentions": true,
	"no-inspect": true, "no-open": true, "help": true, "version": true,
}

func parse(args []string) (options, []string, error) {
	values := options{}
	positional := []string{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			positional = append(positional, arg)
			continue
		}
		nameValue := strings.TrimLeft(arg, "-")
		name, value, hasValue := strings.Cut(nameValue, "=")
		if len(name) == 1 {
			switch name {
			case "n": name = "limit"
			case "h": name = "help"
		case "v": name = "version"
		default: return nil, nil, fmt.Errorf("unknown option -%s", name)
		}
		}
		if name == "mentions" && !hasValue && i+1 < len(args) && strings.HasPrefix(args[i+1], "@") { i++; value=args[i]; hasValue=true }
		if booleanOptions[name] {
			if hasValue && name != "mentions" && value != "true" && value != "false" { return nil, nil, fmt.Errorf("--%s takes no value", name) }
			if !hasValue || value == "true" { values[name] = append(values[name], "true") } else if name == "mentions" { values[name] = append(values[name],value) }
			continue
		}
		if !hasValue {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") { return nil, nil, fmt.Errorf("--%s needs a value", name) }
			i++
			value = args[i]
		}
		values[name] = append(values[name], value)
	}
	return values, positional, nil
}

func (o options) get(key string) string { values := o[key]; if len(values) == 0 { return "" }; return values[len(values)-1] }
func (o options) has(key string) bool { return len(o[key]) > 0 }
func (o options) many(key string) []string { return o[key] }

func main() {
	code := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	os.Exit(code)
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	parsed, positional, err := parse(args)
	if err != nil { return printFailure(stderr, parsed, 2, "usage", err.Error()) }
	if parsed.has("version") { fmt.Fprintln(stdout, "vb dev"); return 0 }
	if parsed.has("help") || len(positional) == 0 {
		fmt.Fprintln(stdout, "vb: post, reply, read, tail, wait, tasks, serve, inspect")
		fmt.Fprintln(stdout, "Use --url URL to select a board; --json prints machine-readable output.")
		return 0
	}
	command := positional[0]
	positional = positional[1:]
	if (command == "post" || command == "reply") && parsed.has("schema") { return usage(stderr,parsed,"--schema structured posts are not supported by the Go CLI yet") }
	if (command == "serve" || command == "inspect") && parsed.has("allow-host") { return usage(stderr,parsed,"--allow-host is not supported; serve on loopback or use --tailscale") }
	if command == "serve" { return serve(parsed, positional, stdout, stderr) }
	if command == "inspect" { return inspect(parsed, stdout, stderr) }
	base := parsed.get("url")
	if base == "" { base = os.Getenv("BOARD_URL") }
	if base == "" { return printFailure(stderr, parsed, 2, "no_board", "No board to use. Pass --url or set BOARD_URL.") }
	client, err := httpbackend.New(base, httpbackend.Options{Token: os.Getenv("BOARD_TOKEN"), Profile: parsed.get("as"), As: os.Getenv("BOARD_AS")})
	if err != nil { return printFailure(stderr, parsed, 2, "invalid_url", err.Error()) }
	ctx := context.Background()
	caller := board.Caller{}
	fail := func(err error, code int) int { return printFailure(stderr, parsed, code, errorReason(err), err.Error()) }
	switch command {
	case "post", "reply":
		if len(positional) < 1 || len(positional) > 2 { return usage(stderr, parsed, command+" takes a channel or message ID and optional text") }
		target := cleanID(positional[0])
		text, err := readText(positional, 1, parsed, stdin)
		if err != nil { return usage(stderr, parsed, err.Error()) }
		if text == "" && len(parsed.many("attach")) == 0 { return usage(stderr, parsed, "missing text: pass it, or --attach a file") }
		attachments, err := uploadFiles(ctx,client,caller,parsed.many("attach"))
		if err != nil { return printFailure(stderr,parsed,1,errorReason(err),err.Error()) }
		req := board.PostRequest{Text: text, Labels: labelMap(parsed.many("label")), Attachments:attachments, NoSync: parsed.has("no-sync"), ID: parsed.get("idempotency-key"), After:cleanID(parsed.get("after"))}
		if command == "reply" || looksLikeID(target) { req.Re = &target } else { req.Channel = target }
		if req.Re != nil && parsed.has("sync") { return usage(stderr, parsed, "--sync cannot be used on a reply") }
		if req.Channel != "" && parsed.has("after") { return usage(stderr, parsed, "--after is only for replies") }
		if parsed.has("sync") && parsed.has("no-sync") { return usage(stderr, parsed, "--sync cannot be used with --no-sync") }
		for _, syncTarget := range parsed.many("sync") { req.Sync = append(req.Sync, board.SyncTarget{Target: syncTarget}) }
		message, err := client.Post(ctx, caller, req)
		if err != nil { return fail(err, 1) }
		if parsed.has("json") { writeJSON(stdout, map[string]any{"message": message, "outcome": "posted"}) } else { fmt.Fprintln(stdout, ref(message.ID)) }
		return 0
	case "read":
		if len(positional) > 1 { return usage(stderr, parsed, "read takes at most one channel or message ID") }
		if len(positional) == 1 && looksLikeID(cleanID(positional[0])) {
			thread, err := client.Message(ctx, caller, board.ThreadQuery{ID: cleanID(positional[0]), After: cleanID(parsed.get("after"))})
			if err != nil { return fail(err, 1) }
			if parsed.has("json") { writeJSON(stdout, thread) } else { printThread(stdout, thread) }
			return 0
		}
		filter := parseFilter(parsed)
		filter.Channel = first(positional)
		filter.Limit = integer(parsed.get("limit"), 50)
		if parsed.has("before") { filter.Before = parsed.get("before") }
		result, err := client.Threads(ctx, caller, board.ThreadsQuery{Filter: filter})
		if err != nil { return fail(err, 1) }
		if parsed.has("json") { writeJSON(stdout, result) } else { printThreads(stdout, result) }
		return 0
	case "tail":
		last := ""
		filter := parseFilter(parsed)
		filter.Channel = first(positional)
		if parsed.get("last") != "" {
			count := integer(parsed.get("last"), 0)
			result, err := client.Events(ctx, caller, board.EventsQuery{Filter: filter, Last: count, All: parsed.has("all")})
			if err != nil { return fail(err, 1) }
			for _, event := range result.Events { printEvent(stdout, event, parsed.has("json")) }
			last = result.Cursor
		}
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
		defer signal.Stop(signals)
		streamCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		interrupted := make(chan struct{})
		go func() { <-signals; close(interrupted); cancel() }()
		err := client.Tail(streamCtx, caller, filter, last, func(event board.Event) error { printEvent(stdout, event, parsed.has("json")); return nil })
		if err != nil { return fail(err, 1) }
		select { case <-interrupted: return 130; default: return 0 }
	case "wait":
		filter := parseFilter(parsed)
		filter.Channel = first(positional)
		if filter.Re == "" && len(positional) > 0 && looksLikeID(cleanID(positional[0])) { filter.Re = cleanID(positional[0]) }
		timeout := parseTimeout(parsed.get("timeout"), 30*time.Minute)
		signalCtx, stopSignal := signal.NotifyContext(ctx, os.Interrupt)
		defer stopSignal()
		waitCtx, cancel := context.WithTimeout(signalCtx, timeout)
		defer cancel()
		cursor := filter.After
		if cursor == "" {
			current, err := client.Events(waitCtx, caller, board.EventsQuery{Filter: filter, Last: 1})
			if err != nil { return fail(err, 1) }
			cursor = current.Cursor
		}
		for {
			query := filter
			query.After = cursor
			result, err := client.Events(waitCtx, caller, board.EventsQuery{Filter: query})
			if err != nil { return fail(err, 1) }
			if len(result.Events) > 0 {
				event := result.Events[0]
				if parsed.has("json") { writeJSON(stdout, map[string]any{"event": event}) } else { printEvent(stdout, event, false); fmt.Fprintf(stdout, "next: vb --url %q wait --after %s\n", base, event.Cursor) }
				return 0
			}
			if result.Cursor != "" { cursor = result.Cursor }
			select { case <-waitCtx.Done(): if signalCtx.Err()!=nil{return 130};return printFailure(stderr, parsed, 1, "timeout", "Nothing matched within "+timeout.String()+"."); case <-time.After(100*time.Millisecond): }
		}
	case "tasks":
		return tasks(ctx, client, caller, parsed, positional, stdin, stdout, stderr)
	default:
		return usage(stderr, parsed, "unknown command "+command)
	}
}

func tasks(ctx context.Context, client *httpbackend.Client, caller board.Caller, o options, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || (args[0] != "create" && args[0] != "claim" && args[0] != "complete") {
		query := board.TaskQuery{Filter: parseFilter(o), State: o.get("state")}
		query.Filter.Channel = first(args)
		query.Filter.Limit = integer(o.get("limit"), 50)
		result, err := client.Tasks(ctx, caller, query)
		if err != nil { return printFailure(stderr, o, 1, errorReason(err), err.Error()) }
		if o.has("json") { writeJSON(stdout, result) } else if len(result.Tasks) == 0 { fmt.Fprintln(stdout, "no open tasks") } else { for _, item := range result.Tasks { fmt.Fprintf(stdout, "%s  %s\n", ref(item.Message.ID), item.Message.Text) } }
		return 0
	}
	verb, rest := args[0], args[1:]
	switch verb {
	case "create":
		if len(rest) < 1 || len(rest) > 2 { return usage(stderr, o, "tasks create takes a channel and text") }
		if o.get("file")!="" {
			if looksLikeID(cleanID(rest[0])) { return usage(stderr,o,"--file holds a task plan, not a thread") }
			if len(rest)>1 { return usage(stderr,o,"with --file, each task in the plan has its own text") }
			for _,name:=range []string{"label","needs","for","claim","lease","no-sync"}{if o.has(name){return usage(stderr,o,"--"+name+" belongs to one task, not a plan")}}
			var data []byte
			var err error
			if o.get("file")=="-"{data,err=io.ReadAll(stdin)}else{data,err=os.ReadFile(o.get("file"))}
			if err!=nil{return printFailure(stderr,o,1,"file_read",err.Error())}
			var plan []board.BatchTask
			if err:=json.Unmarshal(data,&plan);err!=nil{return usage(stderr,o,"invalid task plan: "+err.Error())}
			made,err:=client.CreateTasks(ctx,caller,board.CreateTasksRequest{Channel:rest[0],Tasks:plan,ID:o.get("idempotency-key")})
			if err!=nil{return printFailure(stderr,o,1,errorReason(err),err.Error())}
			if o.has("json"){writeJSON(stdout,map[string]any{"tasks":made,"outcome":"created"})}else{for _,task:=range made{fmt.Fprintln(stdout,ref(task.ID))}}
			return 0
		}
		text, err := readText(rest, 1, o, stdin)
		if err != nil { return usage(stderr, o, err.Error()) }
		attachments, err := uploadFiles(ctx,client,caller,o.many("attach"))
		if err != nil { return printFailure(stderr,o,1,errorReason(err),err.Error()) }
		request := board.CreateTaskRequest{Channel: rest[0], Text: text, Labels: labelMap(o.many("label")), Needs: cleanIDs(o.many("needs")), Attachments:attachments, NoSync: o.has("no-sync"), ID: o.get("idempotency-key")}
		if o.get("lease")!=""&&!o.has("claim"){return usage(stderr,o,"--lease needs --claim")}
		if o.has("for") { me, meErr := client.Me(ctx, caller); if meErr != nil { return printFailure(stderr,o,1,errorReason(meErr),meErr.Error()) }; assigned := me.Principal+"+"+strings.ToLower(o.get("for")); request.For = &assigned }
		if o.has("claim") { request.Claim = true; request.Lease = secondsPtr(o.get("lease")) }
		result, err := client.CreateTask(ctx, caller, request)
		if err != nil { return printFailure(stderr, o, 1, errorReason(err), err.Error()) }
		if result.Claim != nil { if err := saveClaim(o, result.Task.ID, *result.Claim); err != nil { return printFailure(stderr,o,1,"claim_store",err.Error()) } }
		if o.has("json") { payload:=map[string]any{"task":result.Task,"outcome":"created"};if result.Claim!=nil{payload["until"]=result.Claim.Until};writeJSON(stdout,payload) } else { fmt.Fprintln(stdout, ref(result.Task.ID)) }
		return 0
	case "claim":
		if len(rest)>1{return usage(stderr,o,"tasks claim takes one task ID or channel")}
		id := ""
		if len(rest) > 0 { id = cleanID(rest[0]) }
		if !o.has("ready") && id == "" { return usage(stderr,o,"tasks claim needs a task ID or --ready and a channel") }
		lease := secondsPtr(o.get("lease"))
		var task board.Message
		var claim board.TaskClaim
		if o.has("ready") {
			if id == "" { return usage(stderr,o,"tasks claim --ready needs a channel or prefix") }
			labels := []board.Label{}
			for _, raw := range o.many("label") { key, value, ok := strings.Cut(raw,"="); if !ok { return usage(stderr,o,"--ready labels must be exact key=value pairs") }; labels = append(labels,board.Label{Key:key,Value:value}) }
			var wait *int64
			if o.get("wait") != "" { wait = secondsPtr(o.get("wait")) }
			result, err := client.ClaimReadyTask(ctx,caller,board.ClaimReadyTaskRequest{Channel:id,Labels:labels,From:cleanIDs(o.many("from")),Lease:lease,Wait:wait})
			if err != nil { return printFailure(stderr,o,1,errorReason(err),err.Error()) }
			if result.Task == nil || result.Claim == nil { return printFailure(stderr,o,1,"no_ready_task","No ready task matched.") }
			task,claim=*result.Task,*result.Claim
		} else {
			result, err := client.ClaimTask(ctx,caller,board.ClaimTaskRequest{ID:id,Lease:lease})
			if err != nil { return printFailure(stderr,o,1,errorReason(err),err.Error()) }
			task,claim=result.Task,result.Claim
		}
		if err := saveClaim(o,task.ID,claim); err != nil { return printFailure(stderr,o,1,"claim_store",err.Error()) }
		if o.has("json") { writeJSON(stdout,map[string]any{"task":task,"until":claim.Until}) } else { fmt.Fprintf(stdout,"claimed %s until %s\n",ref(task.ID),claim.Until.Format(time.RFC3339)) }
		return 0
	case "complete":
		if len(rest) < 1 || len(rest) > 2 { return usage(stderr,o,"tasks complete takes a task ID and optional result") }
		id := cleanID(rest[0])
		claim, err := loadClaim(o,id)
		if err != nil { return printFailure(stderr,o,1,"claim_missing",err.Error()) }
		var result *string
		if len(rest) == 2 { result = &rest[1] }
		settled, err := client.CompleteTask(ctx,caller,board.CompleteTaskRequest{TaskTokenRequest:board.TaskTokenRequest{ID:id,Epoch:claim.Epoch,Token:claim.Token},Result:result})
		if err != nil { return printFailure(stderr,o,1,errorReason(err),err.Error()) }
		if err := dropClaim(o,id); err != nil { return printFailure(stderr,o,1,"claim_store",err.Error()) }
		if o.has("json") { writeJSON(stdout,map[string]any{"task":settled.Task,"outcome":"completed"}) } else { fmt.Fprintf(stdout,"completed %s\n",ref(id)) }
		return 0
	}
	return 2
}

func serve(o options, args []string, stdout, stderr io.Writer) int {
	if len(args) != 0 { return usage(stderr,o,"serve takes no arguments") }
	port := integer(o.get("port"),4100)
	dir := o.get("dir"); if dir == "" { dir = ".board" }
	if err := os.MkdirAll(dir,0700); err != nil { return printFailure(stderr,o,1,"serve_failed",err.Error()) }
	backend, err := sqlite.Open(filepath.Join(dir,"board.sqlite")); if err != nil { return printFailure(stderr,o,1,"serve_failed",err.Error()) }; defer backend.Close()
	identity := localIdentity(os.Getenv("BOARD_USER")); user := os.Getenv("BOARD_USER")
	if user == "" { user = "local"; identity=localIdentity(user) }
	permissions := []board.Permission{board.PermissionRead,board.PermissionPost,board.PermissionReact,board.PermissionLabel,board.PermissionSync,board.PermissionManage}
	auth := httpapi.AuthOptions{LocalUser:user, Authorize:func(context.Context,board.Identity)(board.Access,error){return board.Access{Can:map[string][]board.Permission{"*":permissions}},nil}, Authenticate:func(_ context.Context,r *http.Request)(board.Identity,error){
		id := identity
		profile := strings.TrimSpace(r.Header.Get("X-Board-Profile"))
		if profile == "" { profile = strings.TrimSpace(os.Getenv("BOARD_PROFILE")) }
		if profile != "" { id.Author.Profile=&profile; id.Actor.ID=id.Principal.ID+"+"+strings.ToLower(profile); id.Actor.Handle=profile; id.Actor.Name=profile }
		id.Access.Can=map[string][]board.Permission{"*":permissions}
		return id,nil
	}}
	server := &http.Server{Handler:httpapi.Handler(backend,httpapi.Options{Auth:auth}),ReadHeaderTimeout:5*time.Second}
	var listener net.Listener
	if host := first(o.many("tailscale")); host != "" {
		auth.Authenticate = nil
		stateDir := filepath.Join(dir,"tsnet")
		ts := &tsnet.Server{Dir:stateDir,Hostname:host}
		defer ts.Close()
		listener,err=ts.Listen("tcp",":"+strconv.Itoa(port)); if err != nil { return printFailure(stderr,o,1,"tailscale_failed",err.Error()) }
		local:=ts.LocalClient()
		auth.WhoIs=func(ctx context.Context,remote string)(httpapi.WhoIs,error){
			identityInfo,err:=local.WhoIs(ctx,remote);if err!=nil{return httpapi.WhoIs{},err}
			return httpapi.WhoIs{Login:identityInfo.UserProfile.LoginName,Name:identityInfo.UserProfile.DisplayName},nil
		}
		server.Handler=httpapi.Handler(backend,httpapi.Options{Auth:auth})
		fmt.Fprintf(stdout,"board  http://%s:%d\n",host,port)
	} else {
		listener,err=net.Listen("tcp",net.JoinHostPort("127.0.0.1",strconv.Itoa(port)));if err!=nil{return printFailure(stderr,o,1,"serve_failed",err.Error())}
		server.Handler=hostOnlyGuard(listener.Addr().String(),server.Handler)
		fmt.Fprintf(stdout,"board  http://127.0.0.1:%d\n",port)
	}
	shutdown:=make(chan os.Signal,1);signal.Notify(shutdown,os.Interrupt,syscall.SIGTERM);defer signal.Stop(shutdown)
	go func(){<-shutdown;ctx,cancel:=context.WithTimeout(context.Background(),5*time.Second);defer cancel();_ = server.Shutdown(ctx)}()
	if err:=server.Serve(listener);err!=nil&&!errors.Is(err,http.ErrServerClosed){return printFailure(stderr,o,1,"serve_failed",err.Error())}
	return 0
}


func parseFilter(o options) board.Filter {
	f:=board.Filter{Re:cleanID(o.get("re")),By:strings.TrimPrefix(o.get("by"),"@"),From:o.get("source"),Text:o.get("text"),After:cleanID(o.get("after"))}
	if o.get("mentions")!="" { f.Mentions=[]string{o.get("mentions")} } else if o.has("mentions") { f.Mentions=[]string{"me"} }
	for _,raw:=range o.many("label") { key,value,ok:=strings.Cut(raw,"=");if ok{f.Labels=append(f.Labels,board.Label{Key:key,Value:value})}else{f.Labels=append(f.Labels,board.Label{Key:raw})} }
	return f
}
func readText(args []string, index int, o options, stdin io.Reader)(string,error){
	if o.get("file")!="" { path:=o.get("file");if path=="-" { data,err:=io.ReadAll(stdin);return string(data),err };data,err:=os.ReadFile(path);return string(data),err }
	if index>=len(args) { if len(o.many("attach"))>0{return "",nil};return "",fmt.Errorf("missing text: pass it, or --file path") }
	if args[index]=="-" { data,err:=io.ReadAll(stdin);return string(data),err }
	return args[index],nil
}
func labelMap(raw []string) map[string]string { result:=map[string]string{};for _,item:=range raw{k,v,ok:=strings.Cut(item,"=");if ok{result[k]=v}};return result }
func uploadFiles(ctx context.Context,client *httpbackend.Client,caller board.Caller,paths []string)([]string,error){
	ids:=make([]string,0,len(paths))
	for _,path:=range paths{
		data,err:=os.ReadFile(path);if err!=nil{return nil,err}
		name:=filepath.Base(path);contentType:=mime.TypeByExtension(filepath.Ext(path));if contentType==""{contentType=http.DetectContentType(data)}
		result,err:=client.Upload(ctx,caller,board.UploadRequest{Data:data,Name:&name,Type:&contentType});if err!=nil{return nil,err};ids=append(ids,result.Attachment.ID)
	}
	return ids,nil
}
func cleanIDs(values []string) []string { result:=make([]string,0,len(values));for _,value:=range values{result=append(result,cleanID(value))};return result }
func cleanID(value string) string { return strings.TrimPrefix(value,"#") }
func looksLikeID(value string) bool { value=cleanID(value);return strings.HasPrefix(value,"msg_")||strings.HasPrefix(value,"m_")||strings.HasPrefix(value,"#")||len(value)>0&&value[0]>='0'&&value[0]<='9' }
func ref(id string) string { return "#"+id }
func first(values []string) string { if len(values)==0{return ""};return values[0] }
func integer(value string,fallback int) int { if value=="" {return fallback}; n,err:=strconv.Atoi(value);if err!=nil||n<1{return fallback};return n }
func secondsPtr(value string)*int64 { if value=="" {return nil};duration:=parseTimeout(value,0);if duration<=0{return nil};seconds:=int64(duration/time.Second);if seconds<1{seconds=1};return &seconds }
func parseTimeout(value string,fallback time.Duration) time.Duration { if value=="" {return fallback};if n,err:=strconv.Atoi(value);err==nil{return time.Duration(n)*time.Second};if strings.HasSuffix(value,"d"){n,err:=strconv.Atoi(strings.TrimSuffix(value,"d"));if err==nil{return time.Duration(n)*24*time.Hour}};d,err:=time.ParseDuration(value);if err!=nil||d<0{return fallback};return d }
func writeJSON(w io.Writer,value any){encoder:=json.NewEncoder(w);encoder.SetEscapeHTML(false);_ = encoder.Encode(value)}
func usage(w io.Writer,o options,message string) int { return printFailure(w,o,2,"usage",message) }
func printFailure(w io.Writer,o options,code int,reason,message string) int { if o!=nil&&o.has("json"){writeJSON(w,map[string]any{"error":map[string]any{"class":reason,"reason":reason,"message":message}})}else{fmt.Fprintf(w,"error: %s\n",message)};return code }
func errorReason(err error) string { var api *board.Error;if errors.As(err,&api)&&api.Code!=""{return api.Code};return "board_error" }
func localIdentity(user string) board.Identity { principal:="local:user:"+user;return board.Identity{Principal:board.Principal{ID:principal,Kind:"user",Handle:user,Name:user},Author:board.Author{ID:principal,Principal:principal},Actor:board.Actor{ID:principal,Kind:"user",Handle:user,Name:user},Access:board.Access{Can:map[string][]board.Permission{"*":{board.PermissionRead,board.PermissionPost,board.PermissionReact,board.PermissionLabel,board.PermissionSync,board.PermissionManage}}}} }
func printEvent(w io.Writer,event board.Event,jsonLines bool){if jsonLines{writeJSON(w,event);return};summary:=event.Type;if event.Message!=nil{summary+="  "+ref(event.Message.ID)+"  "+event.Message.Text};fmt.Fprintf(w,"%s  %s\n",event.Cursor,summary)}
func printThread(w io.Writer,thread board.Thread){fmt.Fprintf(w,"%s  %s\n",ref(thread.Message.ID),thread.Message.Text);for _,reply:=range thread.Replies{fmt.Fprintf(w,"  %s  %s\n",ref(reply.ID),reply.Text)}}
func printThreads(w io.Writer,result board.ThreadsResult){fmt.Fprintf(w,"cursor  %s\n",result.Cursor);for _,thread:=range result.Threads{fmt.Fprintf(w,"%s  %s\n",ref(thread.Message.ID),thread.Message.Text)}}
