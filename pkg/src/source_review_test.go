package src_test
import("testing";"github.com/qiangli/yoke/pkg/src";gogit "github.com/go-git/go-git/v5")
func TestReviewSourceUndoCannotRemoveMigration(t *testing.T){
home:=t.TempDir();t.Setenv("BASHY_HOME",home);_,pristine:=seedFixture(t,home);fetchAt(t,home,pristine);reviewWaiver(t,home);dir:=destOf(home)
r,e:=gogit.PlainOpen(dir);if e!=nil{t.Fatal(e)};cfg,e:=r.Config();if e!=nil{t.Fatal(e)};cfg.User.Name=m2AuthorName;cfg.User.Email=m2AuthorEmail;if e=r.SetConfig(cfg);e!=nil{t.Fatal(e)}
if e=src.CreateBranch(home,"yoke","db-forward");e!=nil{t.Fatal(e)}
writeWork(t,dir,"migrations/001.sql","create table plants(id int);");commitWork(t,dir,"add migration")
p,e:=src.OpenPR(home,"yoke","db-forward","add migration","");if e!=nil{t.Fatal(e)};if _,e=src.MergePR(home,p.ID);e!=nil{t.Fatal(e)}
before:=resolve(t,dir,"local");got,e:=src.UndoLastMergedPR(home,"yoke","fixture-owner");after:=resolve(t,dir,"local")
if e==nil||before!=after{t.Fatalf("source migration reverted: err=%v state=%s local_changed=%v",e,got.State,before!=after)}
}
