package assay_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/abellagonzalo/assay"
)

// upload is one file part a multipart server received.
type upload struct{ name, contentType, content string }

// multipartServer answers 200 to every multipart request and keeps the
// form fields and the file parts it received, by field name.
func multipartServer(t *testing.T) (*httptest.Server, *map[string][]string, map[string]upload) {
	t.Helper()
	fields := map[string][]string{}
	files := map[string]upload{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		fields = r.MultipartForm.Value
		for field, fhs := range r.MultipartForm.File {
			f, _ := fhs[0].Open()
			data, _ := io.ReadAll(f)
			files[field] = upload{fhs[0].Filename, fhs[0].Header.Get("Content-Type"), string(data)}
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &fields, files
}

// uploadFlow is a flow whose verify makes one call.
func uploadFlow(call string) string {
	return "\"\"\"Uploads a file.\"\"\"\n\ndef verify(ctx, api):\n    ctx.step(\"Upload\")\n    " + call + "\n"
}

func TestAResourceIsUploadedWithItsBasenameAndContentTypeAlongsideFormFields(t *testing.T) {
	srv, fields, files := multipartServer(t)
	root := project(t, map[string]string{
		"config.yaml":                httpConfig(srv.URL, ""),
		"resources/invoices/inv.pdf": "%PDF-1.4",
		"flows/f.star":               uploadFlow(`api.post("/upload", form = {"kind": "invoice"}, files = {"doc": resource("@resources/invoices/inv.pdf")})`),
	})

	res := runWith(t, root, assay.RunOptions{})

	if v := flowVerdict(t, res); v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict %q (%s), want pass", v.Verdict, v.Reason)
	}
	if got := (*fields)["kind"]; len(got) != 1 || got[0] != "invoice" {
		t.Errorf("server got form fields %v, want kind=invoice", *fields)
	}
	if got, want := files["doc"], (upload{"inv.pdf", "application/pdf", "%PDF-1.4"}); got != want {
		t.Errorf("server got file %+v, want %+v", got, want)
	}
}

func TestACallRecordsAResourceByPathAndSha256NotItsContent(t *testing.T) {
	srv, _, _ := multipartServer(t)
	root := project(t, map[string]string{
		"config.yaml":       httpConfig(srv.URL, ""),
		"resources/doc.txt": "resource-bytes-7q",
		"flows/f.star":      uploadFlow(`api.post("/upload", files = {"doc": resource("@resources/doc.txt")})`),
	})

	res := runWith(t, root, assay.RunOptions{})

	if v := flowVerdict(t, res); v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict %q (%s), want pass", v.Verdict, v.Reason)
	}
	// sha256("resource-bytes-7q")
	const sum = "1834d4af83953588d542104caff6e8637cce907c5f21de764fca41648229b1a0"
	started, finished := calls(t, res.RunDir)
	files, _ := started[0].Args["files"].(map[string]any)
	want := map[string]any{"resource": "@resources/doc.txt", "size": float64(17), "sha256": sum}
	if got := files["doc"]; !reflect.DeepEqual(got, want) {
		t.Errorf("call_started files[doc] = %#v, want %#v", got, want)
	}
	req, _ := finished[0].Detail["request"].(map[string]any)
	body, _ := req["body"].(map[string]any)
	parts, _ := body["files"].([]any)
	if len(parts) != 1 {
		t.Fatalf("recorded body = %#v, want one file part", req["body"])
	}
	part := parts[0].(map[string]any)
	if part["resource"] != "@resources/doc.txt" || part["sha256"] != sum || part["filename"] != "doc.txt" || part["size"] != float64(17) {
		t.Errorf("recorded part = %#v, want the resource's path, sha256, basename and size", part)
	}
	events, err := os.ReadFile(filepath.Join(res.RunDir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(events), "resource-bytes-7q") {
		t.Error("events.jsonl holds the resource's content")
	}
}

func TestACheckReportsAResourcePathThatIsMissingOrLeavesResources(t *testing.T) {
	cases := map[string]struct{ path, code string }{
		"missing":          {"@resources/nope.pdf", "resource_missing"},
		"a directory":      {"@resources/dir", "resource_missing"},
		"parent directory": {"@resources/../config.yaml", "resource_path"},
		"nested parent":    {"@resources/dir/../../config.yaml", "resource_path"},
		"absolute":         {"/etc/passwd", "resource_path"},
		"absolute inside":  {"@resources//etc/passwd", "resource_path"},
		"relative":         {"resources/a.txt", "resource_path"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			problems := check(t, project(t, map[string]string{
				"config.yaml":         httpConfig("http://localhost", ""),
				"resources/a.txt":     "a",
				"resources/dir/b.txt": "b",
				"flows/f.star":        uploadFlow(`api.post("/upload", files = {"doc": resource("` + tc.path + `")})`),
			}))
			wantProblem(t, problems, tc.code, flowFile, 5, 50)
		})
	}
}

func TestAResourcePathInAHelperIsChecked(t *testing.T) {
	problems := check(t, helperProject(t, `"""Uses a helper."""

load("@helpers/docs.star", "doc")

def verify(ctx):
    ctx.step("x")
    doc()
`, map[string]string{"docs.star": `"""Resources."""

def doc():
    """The document."""
    return resource("@resources/nope.pdf")
`}))
	wantProblem(t, problems, "resource_missing", ".assay/helpers/docs.star", 5, 21)
}

func TestAResourceThatExistsIsNoProblem(t *testing.T) {
	problems := check(t, project(t, map[string]string{
		"config.yaml":     httpConfig("http://localhost", ""),
		"resources/a.txt": "a",
		"flows/f.star":    uploadFlow(`api.post("/upload", files = {"doc": resource("@resources/a.txt")})`),
	}))
	for _, p := range problems {
		if strings.HasPrefix(p.Code, "resource_") {
			t.Errorf("problem %s, want no resource problem", at(p))
		}
	}
}

func TestAResourcePathKnownOnlyAtRunTimeIsRejectedWhenItLeavesResources(t *testing.T) {
	srv, got := echoServer(t)
	root := project(t, map[string]string{
		"config.yaml":  httpConfig(srv.URL, ""),
		"flows/f.star": uploadFlow(`api.post("/upload", files = {"doc": resource("@resources/" + ".." + "/config.yaml")})`),
	})

	v := flowVerdict(t, runWith(t, root, assay.RunOptions{}))

	if v.Verdict != assay.VerdictError || v.Kind != assay.KindAuthor || !strings.Contains(v.Reason, "leaves resources/") {
		t.Errorf("verdict %q kind %q (%s), want error/author saying the path leaves resources/", v.Verdict, v.Kind, v.Reason)
	}
	if len(*got) != 0 {
		t.Errorf("server got %d requests, want none", len(*got))
	}
}

func TestAFileEntryWithoutAFilenameIsNamedAfterItsResourceOrElseItsField(t *testing.T) {
	srv, _, files := multipartServer(t)
	root := project(t, map[string]string{
		"config.yaml":       httpConfig(srv.URL, ""),
		"resources/doc.csv": "a,b",
		"flows/f.star": uploadFlow(`api.post("/upload", files = {
        "inline": {"content": b"\x00\x01"},
        "renamed": {"content": resource("@resources/doc.csv"), "filename": "other.txt"},
        "typed": {"content": resource("@resources/doc.csv"), "content_type": "text/plain"},
    })`),
	})

	res := runWith(t, root, assay.RunOptions{})

	if v := flowVerdict(t, res); v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict %q (%s), want pass", v.Verdict, v.Reason)
	}
	want := map[string]upload{
		"inline":  {"inline", "application/octet-stream", "\x00\x01"},
		"renamed": {"other.txt", "text/plain; charset=utf-8", "a,b"},
		"typed":   {"doc.csv", "text/plain", "a,b"},
	}
	if !reflect.DeepEqual(files, want) {
		t.Errorf("server got files %+v, want %+v", files, want)
	}
}

func TestAResourceOutsideFilesIsAnAuthorErrorThatSendsNothing(t *testing.T) {
	cases := map[string]string{
		"json":   `api.post("/x", json = {"doc": resource("@resources/doc.txt")})`,
		"form":   `api.post("/x", form = {"doc": resource("@resources/doc.txt")})`,
		"params": `api.get("/x", params = {"doc": resource("@resources/doc.txt")})`,
	}
	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			srv, got := echoServer(t)
			root := project(t, map[string]string{
				"config.yaml":       httpConfig(srv.URL, ""),
				"resources/doc.txt": "resource-bytes-7q",
				"flows/f.star":      uploadFlow(call),
			})

			res := runWith(t, root, assay.RunOptions{})

			if v := flowVerdict(t, res); v.Verdict != assay.VerdictError || v.Kind != assay.KindAuthor {
				t.Errorf("verdict %q kind %q (%s), want error/author", v.Verdict, v.Kind, v.Reason)
			}
			if len(*got) != 0 {
				t.Errorf("server got %d requests, want none", len(*got))
			}
			events, err := os.ReadFile(filepath.Join(res.RunDir, "events.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(events), "resource-bytes-7q") || strings.Contains(string(events), "cmVzb3VyY2UtYnl0ZXMtN3E") {
				t.Error("events.jsonl holds the resource's content")
			}
		})
	}
}

func TestAResourcePathPassedByNameIsChecked(t *testing.T) {
	problems := check(t, project(t, map[string]string{
		"config.yaml":  httpConfig("http://localhost", ""),
		"flows/f.star": uploadFlow(`api.post("/upload", files = {"doc": resource(path = "@resources/nope.pdf")})`),
	}))
	wantProblem(t, problems, "resource_missing", flowFile, 5, 57)
}

// symlink makes link, a path under the project's .assay/ in root, a
// symlink to target.
func symlink(t *testing.T, root, link, target string) {
	t.Helper()
	path := filepath.Join(root, ".assay", link)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("no symlinks: %v", err)
	}
}

// outsideFile writes a file outside any project and gives its path.
func outsideFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAResourceSymlinkedFromOutsideResourcesIsAnAuthorErrorThatSendsNothing(t *testing.T) {
	cases := map[string]struct {
		link, rest string
		// dir links the directory that holds the outside file, not the file.
		dir bool
	}{
		"file":      {"resources/link.txt", "link.txt", false},
		"directory": {"resources/dir", "dir/secret.txt", true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			target := outsideFile(t, "secret.txt", "outside-secret-9z")
			if tc.dir {
				target = filepath.Dir(target)
			}
			srv, got := echoServer(t)
			// The path is built at run time, so check cannot stop the run
			// before resource() sees it.
			root := project(t, map[string]string{
				"config.yaml":  httpConfig(srv.URL, ""),
				"flows/f.star": uploadFlow(`api.post("/upload", files = {"doc": resource("@resources/" + "` + tc.rest + `")})`),
			})
			symlink(t, root, tc.link, target)

			v := flowVerdict(t, runWith(t, root, assay.RunOptions{}))

			if v.Verdict != assay.VerdictError || v.Kind != assay.KindAuthor || !strings.Contains(v.Reason, "symlink") {
				t.Errorf("verdict %q kind %q (%s), want error/author naming the symlink", v.Verdict, v.Kind, v.Reason)
			}
			if len(*got) != 0 {
				t.Errorf("server got %d requests, want none", len(*got))
			}
		})
	}
}

func TestACheckReportsAResourceSymlinkByWhereItLeads(t *testing.T) {
	cases := map[string]struct {
		link string
		// target gives where the link points, given a file outside the project.
		target     func(outside string) string
		path, code string
	}{
		"to a file outside":      {"resources/link.txt", func(f string) string { return f }, "@resources/link.txt", "resource_path"},
		"to a directory outside": {"resources/dir", filepath.Dir, "@resources/dir/secret.txt", "resource_path"},
		"dangling":               {"resources/link.txt", func(f string) string { return f + ".nope" }, "@resources/link.txt", "resource_missing"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			target := tc.target(outsideFile(t, "secret.txt", "outside-secret-9z"))
			root := project(t, map[string]string{
				"config.yaml":  httpConfig("http://localhost", ""),
				"flows/f.star": uploadFlow(`api.post("/upload", files = {"doc": resource("` + tc.path + `")})`),
			})
			symlink(t, root, tc.link, target)

			wantProblem(t, check(t, root), tc.code, flowFile, 5, 50)
		})
	}
}

func TestAResourceSymlinkThatStaysInResourcesUploadsItsTarget(t *testing.T) {
	srv, _, files := multipartServer(t)
	root := project(t, map[string]string{
		"config.yaml":                httpConfig(srv.URL, ""),
		"resources/invoices/inv.pdf": "%PDF-1.4",
		"flows/f.star":               uploadFlow(`api.post("/upload", files = {"doc": resource("@resources/latest.pdf")})`),
	})
	symlink(t, root, "resources/latest.pdf", "invoices/inv.pdf")

	for _, p := range check(t, root) {
		if strings.HasPrefix(p.Code, "resource_") {
			t.Errorf("problem %s, want no resource problem", at(p))
		}
	}
	if v := flowVerdict(t, runWith(t, root, assay.RunOptions{})); v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict %q (%s), want pass", v.Verdict, v.Reason)
	}
	if got := files["doc"].content; got != "%PDF-1.4" {
		t.Errorf("server got %q, want the target's content", got)
	}
}

func TestResourcesResolveInAProjectReachedThroughASymlink(t *testing.T) {
	srv, _, files := multipartServer(t)
	dir := project(t, map[string]string{
		"config.yaml":       httpConfig(srv.URL, ""),
		"resources/doc.txt": "doc",
		"flows/f.star":      uploadFlow(`api.post("/upload", files = {"doc": resource("@resources/doc.txt")})`),
	})
	root := filepath.Join(t.TempDir(), "repo")
	if err := os.Symlink(dir, root); err != nil {
		t.Skipf("no symlinks: %v", err)
	}

	if v := flowVerdict(t, runWith(t, root, assay.RunOptions{})); v.Verdict != assay.VerdictPass {
		t.Fatalf("verdict %q (%s), want pass", v.Verdict, v.Reason)
	}
	if got := files["doc"].content; got != "doc" {
		t.Errorf("server got %q, want the resource", got)
	}
}
