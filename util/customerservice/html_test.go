package customerservice

import (
	"strings"
	"testing"
)

func TestCustomerServiceHTMLLifecycle(t *testing.T) {
	const base = `{"links":{"customerService":"https://chat.example.org/visit"},"trade":{"enabled":true}}`
	file := HTMLFile{Filename: "客服.htm", Content: "<!doctype html><title>客服</title>"}
	stored, err := WithHTML(base, file)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := PreserveConfig(`{"trade":{"enabled":false}}`, stored)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := HTMLFromConfig(updated); err != nil || got != file {
		t.Fatalf("published file was lost: %v", err)
	}
	cleared, err := WithHTML(updated, HTMLFile{})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := HTMLFromConfig(cleared); err != nil || got != (HTMLFile{}) {
		t.Fatalf("file still published: %v", err)
	}
	if link, err := FromConfig(cleared); err != nil || link != "https://chat.example.org/visit" {
		t.Fatalf("legacy link was lost: %v", err)
	}
}

func TestCustomerServiceHTMLValidation(t *testing.T) {
	for _, file := range []HTMLFile{
		{Filename: "../chat.html", Content: "<html></html>"},
		{Filename: "chat.txt", Content: "<html></html>"},
		{Filename: "chat.html", Content: "plain text"},
		{Filename: "chat.html", Content: "<html>\xff</html>"},
		{Filename: "chat.html", Content: "<html>" + strings.Repeat("x", 256*1024)},
	} {
		if err := file.Validate(); err == nil {
			t.Errorf("accepted invalid file %q (%d bytes)", file.Filename, len(file.Content))
		}
	}
}
