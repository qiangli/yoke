package ref

import "testing"

func TestRecordURI(t *testing.T) {
	for _, s := range []string{"bashy://team-a/todo/x", "bashy:kb/a/b", "bashy:app/todo/x", "bashy:notes/x", "bashy:todo/a%23b", "bashy:app/files-demo/x"} {
		l, err := ParseLocator(s)
		if err != nil {
			t.Fatal(err)
		}
		again, err := ParseLocator(l.String())
		if err != nil {
			t.Fatal(err)
		}
		if got, err := again.URI(); got != s || err != nil {
			t.Errorf("%s -> %q %v", s, got, err)
		}
	}
	for _, s := range []string{"bashy://a:b/todo/x", "bashy:app/a/x/y", "bashy:todo/%2F", "bashy://a@b/todo/x", "bashy:todo/%7f", "bashy:todo/%2e.", "bashy:todo/x?", "bashy:todo/a#", "bashy:todo/%5c"} {
		if _, err := ParseLocator(s); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
	for _, s := range []string{"todo:x@host", "todo:x@owner:a%2Fb", "dir:x", "todo:x!/inner"} {
		l, err := ParseLocator(s)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = l.URI(); err == nil {
			t.Errorf("printed %q", s)
		}
	}
}
