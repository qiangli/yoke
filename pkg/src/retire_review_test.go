package src_test
import("context";"errors";"os";"path/filepath";"testing";"time";gogit "github.com/go-git/go-git/v5";"github.com/go-git/go-git/v5/plumbing/object";"github.com/qiangli/yoke/pkg/fleet";"github.com/qiangli/yoke/pkg/shape/state";"github.com/qiangli/yoke/pkg/src")
func TestReviewRefusedRetireKeepsRegistration(t *testing.T){
 home:=t.TempDir();t.Setenv("BASHY_HOME",home)
 cat:=fleet.New(fleet.WithoutCloudOverlay());app,err:=fleet.NewBlankShapedApp(cat,fleet.App{Name:"retire-fixture",Label:"Retire fixture"});if err!=nil{t.Fatal(err)}
 r,err:=gogit.PlainOpen(app.Source);if err!=nil{t.Fatal(err)};wt,_:=r.Worktree();if err=os.WriteFile(filepath.Join(app.Source,"schema.prisma"),[]byte("model Plant { id Int @id }"),0600);err!=nil{t.Fatal(err)};wt.Add("schema.prisma");rev,err:=wt.Commit("fresh schema app",&gogit.CommitOptions{Author:&object.Signature{Name:"fixture",Email:"fixture@example.invalid",When:time.Now()}});if err!=nil{t.Fatal(err)}
 s,err:=state.OpenAt(home,app.Name,"alice");if err!=nil{t.Fatal(err)};st:=state.State{ActiveRevision:rev.String()};if err=st.StartGenie(rev.String(),app.Name,"synthetic fresh app",true);err!=nil{t.Fatal(err)};if err=s.SetActive(st,rev.String(),state.Switch{});err!=nil{t.Fatal(err)}
 _,err=src.UndoSealed(context.Background(),home,app.Name,"alice",src.RestoreSealedOptions{})
 if !errors.Is(err,state.ErrDatabaseAcceptanceRequired){t.Fatalf("expected database refusal, got %v",err)}
 after,_:=s.Read();_,registered:=fleet.New(fleet.WithoutCloudOverlay()).App(app.Name)
 if !registered||after.ActiveRevision!=rev.String(){t.Fatalf("refused retirement mutated app: registered=%v active_unchanged=%v",registered,after.ActiveRevision==rev.String())}
}
