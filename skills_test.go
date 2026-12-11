package mcp_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"

	mcp "github.com/reusserdesign/laravel-go-mcp"
	"github.com/reusserdesign/laravel-go-mcp/mcptest"
)

// skillsClient serves server from an application whose base path is
// testdata, so relative skill paths are under testdata/resources.
func skillsClient(t *testing.T, server *mcp.Server) *mcptest.Client {
	t.Helper()

	base, err := filepath.Abs("testdata")
	if err != nil {
		t.Fatal(err)
	}
	app := laraveltest.New(t, laravel.Options{}, laraveltest.Env(map[string]string{"APP_BASE_PATH": base, "APP_URL": "https://app.example.test"}))

	return mcptest.New(t, app.Context(), server)
}

type WeatherReportSkill struct{}

func (WeatherReportSkill) Path() string { return "skills/weather-report" }

func skilled(skills ...mcp.Skill) *mcp.Server {
	return &mcp.Server{Name: "Skilled", Tools: []mcp.Tool{CurrentWeatherTool{}}, Skills: skills}
}

func TestSkillsAreListedWithTheirFrontmatterAndFiles(t *testing.T) {
	client := skillsClient(t, skilled(WeatherReportSkill{}))

	skills := client.Skills().AssertCount(1).AssertRegistered("skill://weather-report/SKILL.md")
	skill := skills.Get("skill://weather-report/SKILL.md")
	equal(t, skill["frontmatter"], map[string]any{
		"name":          "weather-report",
		"description":   "Writes a weather report: call it when asked for a forecast.",
		"license":       "MIT",
		"compatibility": "Needs the current-weather tool.",
		"metadata":      map[string]any{"author": "reusser", "version": "1.0"},
		"allowed-tools": []any{"current-weather", "get-forecast"},
	})

	var uris []string
	for _, resource := range skill["resources"].([]any) {
		uris = append(uris, resource.(map[string]any)["uri"].(string))
	}
	equal(t, uris, []string{
		"skill://weather-report/SKILL.md",
		"skill://weather-report/references/chart.png",
		"skill://weather-report/references/units.md",
	})

	units := "# Units\n\nUse Celsius unless asked.\n"
	digest := sha256.Sum256([]byte(units))
	equal(t, skill["resources"].([]any)[2], map[string]any{
		"uri":    "skill://weather-report/references/units.md",
		"digest": "sha256:" + hex.EncodeToString(digest[:]),
		"size":   float64(len(units)),
	})
}

func TestServersWithSkillsAdvertiseTheExtension(t *testing.T) {
	client := skillsClient(t, skilled(WeatherReportSkill{}))
	capabilities := client.Request("server/discover", nil).Result()["capabilities"].(map[string]any)
	equal(t, capabilities["extensions"], map[string]any{mcp.SkillExtension: map[string]any{}})

	plain := skillsClient(t, skilled())
	capabilities = plain.Request("server/discover", nil).Result()["capabilities"].(map[string]any)
	if _, ok := capabilities["extensions"]; ok {
		t.Errorf("a server without skills advertised %v", capabilities["extensions"])
	}
	plain.Request("skills/list", nil).AssertErrorCode(mcp.CodeMethodNotFound)
}

func TestASkillIsGotByItsURI(t *testing.T) {
	client := skillsClient(t, skilled(WeatherReportSkill{}))

	skill := client.Skill("skill://weather-report/SKILL.md").AssertOK().AssertName("weather-report").Result()["skill"].(map[string]any)
	equal(t, skill["uri"], "skill://weather-report/SKILL.md")

	client.Request("skills/get", map[string]any{"uri": "skill://nope/SKILL.md"}).
		AssertHasErrors("The [uri] parameter must be the URI of a registered skill.")
}

func TestSkillFilesAreReadAsResources(t *testing.T) {
	client := skillsClient(t, skilled(WeatherReportSkill{}))

	listed := client.Resources().AssertRegistered("skill://weather-report/SKILL.md").Get("skill://weather-report/SKILL.md")
	equal(t, listed["mimeType"], "text/markdown")
	equal(t, listed["description"], "Writes a weather report: call it when asked for a forecast.")

	client.Resource("skill://weather-report/SKILL.md").AssertOK().AssertSee("# Weather Report")
	client.Resource("skill://weather-report/references/units.md").AssertOK().AssertSee("Use Celsius")

	chart := client.Resource("skill://weather-report/references/chart.png").AssertOK().Result()["contents"].([]any)[0].(map[string]any)
	equal(t, chart["mimeType"], "image/png")
	equal(t, chart["blob"], base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\n\x00\xff")))

	client.Resource("skill://weather-report/.secret").AssertErrorCode(mcp.CodeInvalidParams)
	client.Resource("skill://weather-report/.hidden/config").AssertErrorCode(mcp.CodeInvalidParams)
	client.Resource("skill://weather-report/../broken/SKILL.md").AssertErrorCode(mcp.CodeInvalidParams)
}

func TestInlineSkillsWriteTheirOwnSKILLmd(t *testing.T) {
	client := skillsClient(t, skilled(mcp.InlineSkill{
		Name:         "unit-conversion",
		Description:  "Converts units: Celsius and Fahrenheit.",
		Instructions: "Multiply by 9/5 and add 32.",
		Files:        map[string]string{"tables/common temps.md": "| C | F |"},
	}))

	skill := client.Skill("skill://unit-conversion/SKILL.md").AssertOK().Result()["skill"].(map[string]any)
	equal(t, skill["frontmatter"], map[string]any{"name": "unit-conversion", "description": "Converts units: Celsius and Fahrenheit."})
	client.Resource("skill://unit-conversion/SKILL.md").AssertSee("Multiply by 9/5 and add 32.")
	client.Resource("skill://unit-conversion/tables/common%20temps.md").AssertOK().AssertSee("| C | F |")
}

func TestInlineSkillsAreServedLikeDirectories(t *testing.T) {
	client := skillsClient(t, skilled(mcp.InlineSkill{
		Name:         "deploy",
		Description:  "Deploy the app: staging, then production.",
		Instructions: "# Deploy",
		Files:        map[string]string{"references/steps.md": "1. Ship it.\n"},
	}))

	skillMD := "---\nname: deploy\ndescription: \"Deploy the app: staging, then production.\"\n---\n\n# Deploy\n"
	digest := func(contents string) string {
		sum := sha256.Sum256([]byte(contents))
		return "sha256:" + hex.EncodeToString(sum[:])
	}
	entry := map[string]any{
		"uri":         "skill://deploy/SKILL.md",
		"frontmatter": map[string]any{"name": "deploy", "description": "Deploy the app: staging, then production."},
		"resources": []any{
			map[string]any{"uri": "skill://deploy/SKILL.md", "digest": digest(skillMD), "size": float64(len(skillMD))},
			map[string]any{"uri": "skill://deploy/references/steps.md", "digest": digest("1. Ship it.\n"), "size": float64(12)},
		},
	}

	equal(t, client.Skills().Get("skill://deploy/SKILL.md"), entry)
	equal(t, client.Skill("skill://deploy/SKILL.md").Result()["skill"], entry)
	equal(t, client.Resource("skill://deploy/SKILL.md").Result()["contents"].([]any)[0].(map[string]any)["text"], skillMD)
	client.Resource("skill://deploy/references/steps.md").AssertOK().AssertSee("1. Ship it.")
	client.Resource("skill://deploy/missing.md").AssertErrorCode(mcp.CodeInvalidParams)
}

func TestInlineSkillsKeepTheLimitsOfDirectories(t *testing.T) {
	files := map[string]string{}
	for i := 1; i <= mcp.MaxSkillFiles; i++ {
		files[fmt.Sprintf("file-%d.md", i)] = "x"
	}
	client := skillsClient(t, skilled(
		mcp.InlineSkill{Name: "Bad Name", Description: "A demo skill.", Instructions: "# Demo"},
		mcp.InlineSkill{Name: "crowded", Description: "A demo skill.", Instructions: "# Demo", Files: files},
		mcp.InlineSkill{Name: "demo", Description: "A demo skill.", Instructions: "# Demo"},
	))

	equal(t, client.Skills().Names(), []string{"skill://demo/SKILL.md"})
}

type memberSkill struct{ mcp.InlineSkill }

func (memberSkill) ShouldRegister(r *mcp.Request) bool { return r.User[User]() != nil }

func TestInlineSkillsMayBeOfferedOnlyToSomeCallers(t *testing.T) {
	client := skillsClient(t, skilled(memberSkill{mcp.InlineSkill{Name: "deploy", Description: "Deploys.", Instructions: "# Deploy"}}))

	client.Skills().AssertCount(0)
	client.ActingAs(taylor(true)).Skills().AssertRegistered("skill://deploy/SKILL.md")
	client.ActingAs(taylor(true)).Resource("skill://deploy/SKILL.md").AssertOK().AssertSee("# Deploy")
}

func TestEmbeddedSkillsReadFromTheirFileSystem(t *testing.T) {
	files := fstest.MapFS{
		"skills/greeting/SKILL.md":  {Data: []byte("---\nname: greeting\ndescription: Greets people.\n---\nSay hello.\n")},
		"skills/greeting/.DS_Store": {Data: []byte("junk")},
	}
	client := skillsClient(t, skilled(mcp.EmbeddedSkill(files, "skills/greeting")))

	skill := client.Skill("skill://greeting/SKILL.md").AssertOK().Result()["skill"].(map[string]any)
	equal(t, len(skill["resources"].([]any)), 1)
}

type customURISkill struct{ uri string }

func (customURISkill) Path() string  { return "skills/weather-report" }
func (s customURISkill) URI() string { return s.uri }

type premiumSkill struct{ WeatherReportSkill }

func (premiumSkill) ShouldRegister(r *mcp.Request) bool { return r.User[User]() != nil }

func TestBrokenSkillsAreReportedAndLeftOut(t *testing.T) {
	client := skillsClient(t, skilled(
		mcp.SkillDirectory("skills/broken"),
		mcp.SkillDirectory("skills/misnamed"),
		mcp.SkillDirectory("skills/missing"),
		customURISkill{uri: "skill://elsewhere/SKILL.md"},
		WeatherReportSkill{},
		customURISkill{uri: "skill://weather-report/SKILL.md"},
	))

	equal(t, client.Skills().Names(), []string{"skill://weather-report/SKILL.md"})
}

func TestSkillsMayLiveAtAnotherURIAndOnlyForSomeCallers(t *testing.T) {
	client := skillsClient(t, skilled(
		customURISkill{uri: "https://skills.example.test/v1/weather-report/SKILL.md"},
		premiumSkill{},
	))

	equal(t, client.Skills().Names(), []string{"https://skills.example.test/v1/weather-report/SKILL.md"})
	client.Resource("https://skills.example.test/v1/weather-report/references/units.md").AssertOK()
	client.ActingAs(taylor(true)).Skills().AssertCount(2)
}

func TestSkillDirectoriesMayBeAbsolute(t *testing.T) {
	absolute, err := filepath.Abs("testdata/resources/skills/weather-report")
	if err != nil {
		t.Fatal(err)
	}

	testServer(t, skilled(mcp.SkillDirectory(absolute))).Skills().AssertRegistered("skill://weather-report/SKILL.md")
}

func TestSkillsAreListedInPages(t *testing.T) {
	server := skilled(
		mcp.InlineSkill{Name: "one", Description: "1", Instructions: "1"},
		mcp.InlineSkill{Name: "two", Description: "2", Instructions: "2"},
		mcp.InlineSkill{Name: "three", Description: "3", Instructions: "3"},
	)
	server.PageSize = 2
	client := skillsClient(t, server)

	page := client.Request("skills/list", nil).Result()
	equal(t, len(page["skills"].([]any)), 2)
	if _, ok := page["nextCursor"]; !ok {
		t.Fatal("no next cursor")
	}
	equal(t, client.Skills().Names(), []string{"skill://one/SKILL.md", "skill://two/SKILL.md", "skill://three/SKILL.md"})
	if !strings.Contains(client.Request("skills/list", nil).JSON()["result"].(map[string]any)["cacheScope"].(string), "private") {
		t.Error("skills/list has no cache hints")
	}
}

func TestSkillsMayBeBuiltForEachRequest(t *testing.T) {
	// Skills kept elsewhere, such as in a database, which change while the
	// server runs.
	stored := []mcp.InlineSkill{{Name: "unit-conversion", Description: "Converts units.", Instructions: "Multiply by 9/5 and add 32."}}
	server := &mcp.Server{Name: "Skilled", Tools: []mcp.Tool{CurrentWeatherTool{}}, SkillsFor: func(*mcp.Request) ([]mcp.Skill, error) {
		skills := make([]mcp.Skill, len(stored))
		for i, skill := range stored {
			skills[i] = skill
		}

		return skills, nil
	}}
	client := skillsClient(t, server)

	capabilities := client.Request("server/discover", nil).Result()["capabilities"].(map[string]any)
	equal(t, capabilities["extensions"], map[string]any{mcp.SkillExtension: map[string]any{}})
	client.Skills().AssertCount(1).AssertRegistered("skill://unit-conversion/SKILL.md")

	stored = append(stored, mcp.InlineSkill{Name: "packing-list", Description: "Writes packing lists.", Instructions: "Check the forecast first."})
	client.Skills().AssertCount(2).AssertRegistered("skill://packing-list/SKILL.md")
	client.Resource("skill://packing-list/SKILL.md").AssertOK().AssertSee("Check the forecast first.")
}
