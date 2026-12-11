package mcp_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"
	"go.laravel.com/storage"

	mcp "github.com/reusserdesign/laravel-go-mcp"
)

type IconedResource struct{}

func (IconedResource) Description() string { return "A report with an icon." }
func (IconedResource) URI() string         { return "reports://daily" }
func (IconedResource) Size() int64         { return 1024 }
func (IconedResource) Icons() []mcp.Icon {
	return []mcp.Icon{{Src: "icons/report.png", MimeType: "image/png"}}
}
func (IconedResource) Annotations() mcp.Annotations {
	return mcp.Annotations{Audience: []mcp.Role{mcp.RoleUser}, Priority: new(0.8), LastModified: "2026-01-12T15:00:58Z"}
}
func (IconedResource) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Text("Daily report."), nil
}

type FailingResource struct{}

func (FailingResource) Description() string { return "Never there." }
func (FailingResource) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Error("The report isn't ready."), nil
}

type TwoPartResource struct{}

func (TwoPartResource) Description() string { return "Two parts." }
func (TwoPartResource) Handle(*mcp.Request) (*mcp.Response, error) {
	return mcp.Text("one").And(mcp.Text("two")), nil
}

// embedding is a tool that answers with whatever answer returns.
type embedding struct {
	answer func(r *mcp.Request) (*mcp.Response, error)
}

func (embedding) Name() string        { return "embed" }
func (embedding) Description() string { return "Embeds things." }
func (e embedding) Handle(r *mcp.Request) (*mcp.Response, error) {
	return e.answer(r)
}

func embed(t *testing.T, answer func(r *mcp.Request) (*mcp.Response, error)) map[string]any {
	t.Helper()

	server := &mcp.Server{Name: "Embeds", Tools: []mcp.Tool{embedding{answer}}}
	result := testServer(t, server).ToolNamed("embed", nil).Result()

	return result
}

func TestLinksToResourcesDescribeThem(t *testing.T) {
	result := embed(t, func(r *mcp.Request) (*mcp.Response, error) {
		return mcp.LinkTo(r, IconedResource{})
	})

	equal(t, path(result, "content.0"), map[string]any{
		"type":        "resource_link",
		"uri":         "reports://daily",
		"name":        "iconed",
		"title":       "Iconed Resource",
		"description": "A report with an icon.",
		"mimeType":    "text/plain",
		"size":        float64(1024),
		"annotations": map[string]any{"audience": []any{"user"}, "priority": 0.8, "lastModified": "2026-01-12T15:00:58Z"},
		"icons":       []any{map[string]any{"src": "https://app.example.test/icons/report.png", "mimeType": "image/png"}},
	})

	if _, err := mcp.LinkTo(t.Context(), CityResource{}); err == nil {
		t.Error("a link to a resource template was made")
	}
}

func TestEmbeddedResourcesCarryTheirContents(t *testing.T) {
	result := embed(t, func(r *mcp.Request) (*mcp.Response, error) {
		guidelines, err := mcp.Embed(r, GuidelinesResource{}, nil)
		if err != nil {
			return nil, err
		}
		city, err := mcp.Embed(r, CityResource{}, map[string]string{"city": "paris"})
		if err != nil {
			return nil, err
		}
		report, err := mcp.Embed(r, IconedResource{}, nil)
		if err != nil {
			return nil, err
		}
		return guidelines.And(city).And(report), nil
	})

	equal(t, path(result, "content.0"), map[string]any{
		"type":     "resource",
		"resource": map[string]any{"uri": "weather://resources/guidelines", "mimeType": "text/markdown", "text": "# Guidelines"},
	})
	equal(t, path(result, "content.1.resource.uri"), "weather://cities/paris")
	if text, _ := path(result, "content.1.resource.text").(string); !strings.Contains(text, "paris") {
		t.Errorf("the city's contents are %q", text)
	}
	equal(t, path(result, "content.2.annotations.priority"), 0.8)
}

func TestEmbeddingAnAppCarriesItsUISettings(t *testing.T) {
	result := embed(t, func(r *mcp.Request) (*mcp.Response, error) {
		return mcp.Embed(r, UndomainedApp{}, nil)
	})

	equal(t, path(result, "content.0.resource.mimeType"), mcp.AppMimeType)
	equal(t, path(result, "content.0.resource._meta.ui"), map[string]any{"prefersBorder": true})
}

func TestEmbeddingFailsForWhatCantBeEmbedded(t *testing.T) {
	result := embed(t, func(r *mcp.Request) (*mcp.Response, error) {
		return mcp.Embed(r, FailingResource{}, nil)
	})
	equal(t, result["isError"], true)
	equal(t, path(result, "content.0.text"), "The report isn't ready.")

	r := mcp.NewRequest(newApp(t).Context(), nil)
	if _, err := mcp.Embed(r, GuidelinesResource{}, map[string]string{"x": "y"}); err == nil {
		t.Error("a plain resource took arguments")
	}
	if _, err := mcp.Embed(r, TwoPartResource{}, nil); err == nil || !strings.Contains(err.Error(), "exactly one content item") {
		t.Errorf("got %v", err)
	}
}

func TestResponsesBecomeEmbeddedResources(t *testing.T) {
	result := embed(t, func(*mcp.Request) (*mcp.Response, error) {
		return mcp.Text("a,b\n1,2").And(mcp.Image([]byte{1}, "image/png")).
			AsResource("reports://daily.csv", "text/csv").
			WithAnnotations(mcp.Annotations{Audience: []mcp.Role{mcp.RoleAssistant}}), nil
	})

	equal(t, path(result, "content.0"), map[string]any{
		"type":        "resource",
		"resource":    map[string]any{"uri": "reports://daily.csv", "mimeType": "text/csv", "text": "a,b\n1,2"},
		"annotations": map[string]any{"audience": []any{"assistant"}},
	})
	equal(t, path(result, "content.1.type"), "image")

	blob := mcp.Blob([]byte("binary")).AsResource("files://blob", "")
	equal(t, len(blob.Content()), 1)
}

func TestFilesComeFromStorageAsImagesOrAudio(t *testing.T) {
	base := t.TempDir()
	app := laraveltest.New(t, laravel.Options{}, laraveltest.Env(map[string]string{"APP_BASE_PATH": base}))
	ctx := app.Context()
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00")
	if err := storage.Put(ctx, "charts/today.png", png); err != nil {
		t.Fatal(err)
	}
	if err := storage.Put(ctx, "notes.txt", []byte("plain text")); err != nil {
		t.Fatal(err)
	}

	image, err := mcp.FromStorage(ctx, "charts/today.png", "")
	if err != nil {
		t.Fatal(err)
	}
	equal(t, image.Content()[0].Text(), "")
	if _, err := mcp.FromStorage(ctx, "notes.txt", ""); err == nil || !strings.Contains(err.Error(), "unsupported MIME type") {
		t.Errorf("got %v", err)
	}
	if _, err := mcp.FromStorage(ctx, "missing.png", ""); err == nil {
		t.Error("a missing file was read")
	}
}

func TestHTMLIsReadFromTheResourcesDirectory(t *testing.T) {
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "resources", "apps"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "resources", "apps", "chart.html"), []byte("<p>chart</p>"), 0o644); err != nil {
		t.Fatal(err)
	}
	app := laraveltest.New(t, laravel.Options{}, laraveltest.Env(map[string]string{"APP_BASE_PATH": base}))

	page, err := mcp.HTML(app.Context(), "apps/chart.html")
	if err != nil || page.Text() != "<p>chart</p>" {
		t.Errorf("got %v, %v", page, err)
	}
	if _, err := mcp.HTML(app.Context(), filepath.Join(base, "missing.html")); err == nil {
		t.Error("a missing file was read")
	}
}

func TestEmbeddedTemplatesNeedEveryVariable(t *testing.T) {
	r := mcp.NewRequest(newApp(t).Context(), nil)

	if _, err := mcp.Embed(r, CityResource{}, nil); err == nil || !strings.Contains(err.Error(), "missing a value for the [city] variable") {
		t.Errorf("got %v", err)
	}
	res, err := mcp.Embed(r, CityResource{}, map[string]string{"city": "san josé"})
	if err != nil {
		t.Fatal(err)
	}
	equal(t, res.Content()[0].Text(), "")
}

type EmbeddingResource struct{}

func (EmbeddingResource) Description() string { return "Embeds another resource." }
func (EmbeddingResource) URI() string         { return "reports://embedding" }
func (EmbeddingResource) Handle(r *mcp.Request) (*mcp.Response, error) {
	return mcp.Embed(r, IconedResource{}, nil)
}

func TestResourcesCantAnswerWithAnEmbeddedResource(t *testing.T) {
	server := &mcp.Server{Name: "Embeds", Resources: []mcp.Resource{EmbeddingResource{}, IconedResource{}}}

	testServer(t, server).Resource("reports://embedding").AssertErrorCode(-32603)
	testServer(t, server).Resource("reports://daily").AssertOK()
}

func TestEmbeddedResourcesMergeAnnotationsOverTheirOwn(t *testing.T) {
	result := embed(t, func(r *mcp.Request) (*mcp.Response, error) {
		res, err := mcp.Embed(r, IconedResource{}, nil)
		if err != nil {
			return nil, err
		}

		return res.MergeAnnotations(mcp.Annotations{Priority: new(0.2)}), nil
	})

	equal(t, path(result, "content.0.annotations"), map[string]any{
		"audience":     []any{"user"},
		"priority":     0.2,
		"lastModified": "2026-01-12T15:00:58Z",
	})
}
