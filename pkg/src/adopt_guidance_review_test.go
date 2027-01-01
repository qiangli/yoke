package src_test
import("strings";"testing";"github.com/qiangli/yoke/pkg/src";"github.com/qiangli/yoke/pkg/shape/state";"github.com/qiangli/yoke/pkg/shape/verify";gogit "github.com/go-git/go-git/v5";"github.com/go-git/go-git/v5/plumbing")
func TestReviewAdoptRefusalHasSupportedNextStep(t *testing.T){
 home:=t.TempDir();t.Setenv("BASHY_HOME",home);dir,_:=setupOfferingFixture(t,home)
 s525a8WriteFile(t,dir,"public/index.html","<h1>Plants</h1>");s525a8WriteFile(t,dir,"contract.bsh","@effects(\"read\")\n");s525a8WriteFile(t,dir,"checks/smoke.bsh","test -s public/index.html\n")
 base:=s525a8Commit(t,dir,"baseline with checks");r,err:=gogit.PlainOpen(dir);if err!=nil{t.Fatal(err)};if err=r.Storer.SetReference(plumbing.NewHashReference("refs/heads/pristine",plumbing.NewHash(base)));err!=nil{t.Fatal(err)}
 s525a8WriteFile(t,dir,"migrations/001.sql","create table plants(id int);");s525a8WriteFile(t,dir,"shape.yaml",s525a8Shape("demo","v1",s525a8Alice));rev:=s525a8Commit(t,dir,"offer migration");s525a8Release(t,home,rev)
 if _,err=src.Offer(home,s525a8App,rev,s525a8Alice,src.OfferOptions{To:[]string{s525a8Bob}});err!=nil{t.Fatal(err)}
 got,err:=src.Adopt(home,s525a8App,"demo",s525a8Bob,src.AdoptOptions{Runner:verify.TrustedRunner{Bin:nativeFixtureShell(t),Effects:[]string{"read"}}})
 if err!=nil&&!strings.Contains(err.Error(),"shape wish"){t.Errorf("refused adoption gives no supported candidate-wish route: %v",err)}
 store,_:=state.OpenAt(home,s525a8App,s525a8Bob);st,_:=store.Read()
 if err==nil||st.ActiveRevision==rev{t.Fatalf("migration adopted without acceptance: result=%+v err=%v active=%s",got,err,st.ActiveRevision)}
}
