package verify
import "testing"
func TestReviewMutableSchemaCanAccompanyNewMigration(t *testing.T){
 d:=MigrationDiff{Added:[]string{"prisma/migrations/20270101_add_posts/migration.sql"},Modified:[]string{"prisma/schema.prisma"}}
 if msg:=d.EditedApprovedMessage();msg!=""{t.Fatalf("new forward migration plus updated declarative schema refused: %s",msg)}
}
