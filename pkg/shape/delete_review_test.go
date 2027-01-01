package shape
import("context";"errors";"os";"path/filepath";"testing")
func TestReviewDeletingSchemaNeedsAcceptance(t *testing.T){
 svc,_,_:=newDBForwardShapeApp(t,false);ctx:=context.Background();owner:=Caller{Principal:"alice@example.test",Actor:"alice",RepresentedUser:"alice@example.test",Tier:"owner"}
 ws:=t.TempDir();copyDir(t,svc.App.SourceDir,ws);schema:=filepath.Join(ws,"schema.prisma");if err:=os.WriteFile(schema,[]byte("model Plant { id Int @id }\n"),0600);err!=nil{t.Fatal(err)}
 c,err:=svc.Import(ctx,owner,Wish{Request:"add schema"},ws);if err!=nil{t.Fatal(err)};if _,err=svc.AcceptDatabaseChange(ctx,owner,c.ID);err!=nil{t.Fatal(err)};if _,err=svc.Approve(ctx,owner,c.ID);err!=nil{t.Fatal(err)}
 if err=os.Remove(schema);err!=nil{t.Fatal(err)};deleted,err:=svc.Import(ctx,owner,Wish{Request:"remove schema"},ws);if err!=nil{t.Fatal(err)}
 got,err:=svc.Approve(ctx,owner,deleted.ID);if !errors.Is(err,ErrDatabaseAcceptanceRequired){t.Fatalf("schema deletion without acceptance: status=%s err=%v notice=%+v",got.Status,err,got.DatabaseChange)}
}
