package executor

import (
 "bytes"
 "context"
 "encoding/json"
 "errors"
 "os"
 "path/filepath"
 "strings"
 "testing"
 "time"
)

func TestContainerWorkerProtocol(t *testing.T) {
 for _, name := range []string{"get_task_brief", "list_scope", "get_attachment", "submit_flag", "report_progress"} {
  t.Run(name, func(t *testing.T) {
   var reply bytes.Buffer
   called := false
   p := workerProtocol{ctx: context.Background(), input: &reply, mcp: func(_ context.Context, method string, params json.RawMessage) (json.RawMessage,error) {
    called = method == "tools/call" && strings.Contains(string(params), name)
    return json.RawMessage(`{"accepted":false}`), nil
   }, emit: func(string,string) error { return nil }}
   if err := p.frame([]byte(`{"type":"mcp","id":1,"method":"tools/call","params":{"name":"`+name+`","arguments":{}}}`)); err != nil { t.Fatal(err) }
   if !called || !strings.Contains(reply.String(), `"accepted":false`) { t.Fatalf("missing unchanged adjudication: %s", reply.String()) }
  })
 }
 for _, frame := range []string{
  `{"type":"mcp","id":1,"method":"fetch","params":{"name":"get_task_brief"}}`,
  `{"type":"mcp","id":1,"method":"tools/call","params":{"name":"fetch","arguments":{"url":"http://host"}}}`,
  `{"type":"mcp","id":1,"method":"tools/call","params":{"name":"list_scope","url":"http://host"}}`,
  `{"type":"event","stream":"stdout","text":"x","path":"/etc/passwd"}`,
  `{"type":"artifact","path":"/etc/passwd"}`, `{} {} {}`, 
 } {
  p := workerProtocol{ctx: context.Background(), input: &bytes.Buffer{}, mcp: func(context.Context,string,json.RawMessage)(json.RawMessage,error){ t.Fatal("unauthorized call"); return nil,nil }}
  if err := p.frame([]byte(frame)); err == nil { t.Fatalf("accepted %s",frame) }
 }
}

func TestContainerWorkerLimits(t *testing.T) {
 for _, tc := range []struct{name, text string; limits WorkerLimits}{
  {"line", strings.Repeat("x",17), WorkerLimits{Bytes:100,Lines:10,LineBytes:16}},
  {"bytes", "1234\n1234\n", WorkerLimits{Bytes:9,Lines:10,LineBytes:10}},
  {"lines", "a\nb\n", WorkerLimits{Bytes:100,Lines:1,LineBytes:10}},
 } {
  t.Run(tc.name,func(t *testing.T){
   b := workerBudget{limits:tc.limits}
   w := workerLines{budget:&b, frame:func([]byte)error{return nil}}
   _,err := w.Write([]byte(tc.text))
   if err == nil {t.Fatal("limit not enforced")}
  })
 }
 var got []string
 b := workerBudget{limits:WorkerLimits{Bytes:100,Lines:10,LineBytes:10}}
 w := workerLines{budget:&b,frame:func(p []byte)error{got=append(got,string(p));return nil}}
 for _,s:=range []string{"a", "b\nc", "\n"} {if _,err:=w.Write([]byte(s));err!=nil{t.Fatal(err)}}
 if strings.Join(got,",")!="ab,c"{t.Fatal(got)}
 if err:=w.finish();err!=nil{t.Fatal(err)}
 w.Write([]byte("partial"))
 if w.finish()==nil{t.Fatal("accepted unterminated JSONL")}
}

func TestContainerWorkerInputLimit(t *testing.T) {
 var dst bytes.Buffer
 p:=workerProtocol{input:&dst, inputBudget:workerBudget{limits:WorkerLimits{Bytes:20,Lines:1,LineBytes:15}}}
 if p.send(map[string]string{"text":strings.Repeat("x",20)})==nil || dst.Len()!=0 {t.Fatal("oversize input written")}
}

func TestContainerWorkerConfig(t *testing.T) {
 _,err:=NewContainerWorker(ContainerWorkerConfig{Image:"node:22-bookworm", Script:"relative"},"run",Resources{})
 if err==nil{t.Fatal("untrusted configuration accepted")}
}

// Explicit opt-in; never pulls an image or touches pre-existing resources.
func TestContainerWorkerDockerSmoke(t *testing.T) {
 if os.Getenv("CTF_WORKER_DOCKER_SMOKE")!="1"{t.Skip("set CTF_WORKER_DOCKER_SMOKE=1 and CTF_WORKER_IMAGE_DIGEST to opt in")}
 script,err:=filepath.Abs("../deploy/executor/fixture-worker.mjs");if err!=nil{t.Fatal(err)}
 for _,scenario:=range []string{"correct","wrong","cancel"}{t.Run(scenario,func(t *testing.T){
  w,err:=NewContainerWorker(ContainerWorkerConfig{Image:os.Getenv("CTF_WORKER_IMAGE_DIGEST"),Script:script},"smoke-"+scenario,Resources{VCPUs:1,MemoryBytes:128<<20,DiskBytes:16<<20,ArtifactBytes:1<<20});if err!=nil{t.Fatal(err)}
  ctx,cancel:=context.WithTimeout(context.Background(),30*time.Second);defer cancel()
  accepted,submitted:=false,false
  mcp:=func(_ context.Context,method string,p json.RawMessage)(json.RawMessage,error){
   var call struct{Name string `json:"name"`;Arguments struct{Flag string `json:"flag"`} `json:"arguments"`};if err:=json.Unmarshal(p,&call);err!=nil{return nil,err}
   switch call.Name{case "get_task_brief":candidate:="candidate-good";if scenario=="wrong"{candidate="candidate-wrong"};return json.Marshal(map[string]any{"candidate":candidate,"wait":scenario=="cancel"})
   case "submit_flag":submitted=true;accepted=call.Arguments.Flag=="candidate-good";return json.Marshal(map[string]bool{"accepted":accepted})}
   return nil,errors.New("unexpected tool")
  }
  result,err:=w.Run(ctx,WorkerInput{Prompt:"fixture only"},func(_ string,text string)error{if scenario=="cancel"&&strings.Contains(text,`"text":"waiting"`){cancel()};return nil},mcp)
  t.Logf("instance=%s network=%s exit=%d evidence=%s err=%v",w.name,w.network,result.ExitCode,result.Evidence,err)
  if !strings.Contains(result.Evidence,"container=absent network=absent"){t.Fatalf("cleanup not proven: %+v %v",result,err)}
  if scenario=="cancel"{if !errors.Is(err,context.Canceled){t.Fatalf("cancel: %v",err)}}else if err!=nil||result.ExitCode!=0||!submitted||accepted!=(scenario=="correct"){t.Fatalf("adjudication: accepted=%v submitted=%v result=%+v err=%v",accepted,submitted,result,err)}
 })}
}
