package webconsole
import("context";"net/http";"os";"path/filepath";"testing")
type reviewMigrationDelegate struct{}
func(reviewMigrationDelegate)Delegate(_ context.Context,r DelegateRequest)(DelegateResult,error){
p:=filepath.Join(r.Dir,"migrations");if err:=os.MkdirAll(p,0700);err!=nil{return DelegateResult{},err};return DelegateResult{Agent:"synthetic",Output:"Added migration."},os.WriteFile(filepath.Join(p,"001.sql"),[]byte("create table plants(id int);"),0600)
}
func TestReviewDraftCannotSaveUnacceptedMigration(t *testing.T){
e:=newDraftEnv(t);e.opts.Shape.Delegate=reviewMigrationDelegate{};e.restart()
e.mustPost("/api/shape/notes/draft","",http.StatusCreated);v:=e.wish("add plant table");if v.Cursor!=1{t.Fatal("missing draft step")}
code,body:=e.post("/api/shape/notes/draft/save","")
if len(e.activator.calls)!=0{t.Fatalf("unaccepted migration activated: calls=%d status=%d body=%s",len(e.activator.calls),code,body)}
}
