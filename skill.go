package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	laravel "go.laravel.com"
	"go.laravel.com/config"
)

// SkillExtension is the extension a server with skills advertises.
const SkillExtension = "io.modelcontextprotocol/skills"

// The limits of one skill's files.
const (
	MaxSkillFiles = 512
	MaxSkillSize  = 16 << 20
)

// Skill is a set of instructions, and the files they refer to, that an agent
// loads when a task calls for it. Its directory holds a SKILL.md whose YAML
// frontmatter names and describes it:
//
//	---
//	name: weather-report
//	description: Writes a weather report. Use it when asked for a forecast.
//	---
//
//	# Weather Report
//
//	Call current-weather for each city, then...
//
// Clients list skills with skills/list, get one with skills/get, and read
// its files as resources at skill://{name}/{file}.
//
//	type WeatherReportSkill struct{}
//
//	func (WeatherReportSkill) Path() string { return "skills/weather-report" }
//
// Path is the skill's directory: absolute, or relative to the application's
// resources directory. The frontmatter's name must match the directory's.
// A skill may also define any of these methods:
//
//	FS() fs.FS                          // Read Path from this file system, such as an embed.FS, instead of the disk.
//	URI() string                        // Defaults to skill://{name}/SKILL.md, and must end with /{name}/SKILL.md.
//	ShouldRegister(r *mcp.Request) bool // Whether to offer the skill to this caller.
//
// [SkillDirectory], [EmbeddedSkill], and [InlineSkill] make skills without
// a type of their own. A skill that can't be read, such as one whose
// frontmatter is invalid, is reported and left out of listings.
type Skill interface {
	Path() string
}

// SkillDirectory is the skill in a directory on disk: absolute, or relative
// to the application's resources directory, such as skills/weather-report.
func SkillDirectory(path string) Skill {
	return directorySkill{path: path}
}

type directorySkill struct{ path string }

func (s directorySkill) Path() string { return s.path }

// EmbeddedSkill is the skill in the directory dir of fsys, such as an
// embed.FS compiled into the application.
func EmbeddedSkill(fsys fs.FS, dir string) Skill {
	return embeddedSkill{fsys: fsys, dir: dir}
}

type embeddedSkill struct {
	fsys fs.FS
	dir  string
}

func (s embeddedSkill) Path() string { return s.dir }
func (s embeddedSkill) FS() fs.FS    { return s.fsys }

// InlineSkill is a skill written in code, or loaded from a database or
// object storage: its SKILL.md is made from Name, Description, and
// Instructions, and Files are its other files, by their paths in the skill,
// such as references/units.md. It has the name, description, and size
// limits of a skill directory.
//
// To offer it only to some callers, embed it in a type with a
// ShouldRegister method.
type InlineSkill struct {
	Name         string
	Description  string
	Instructions string
	Files        map[string]string
}

// Path is the skill's name, which is the directory its files are in.
func (s InlineSkill) Path() string { return s.Name }

func (s InlineSkill) contents() map[string][]byte {
	files := map[string][]byte{}
	for name, contents := range s.Files {
		files[name] = []byte(contents)
	}
	files["SKILL.md"] = []byte("---\nname: " + yamlString(s.Name) + "\ndescription: " + yamlString(s.Description) + "\n---\n\n" + s.Instructions + "\n")

	return files
}

// loadedSkill is a skill whose files and frontmatter were read.
type loadedSkill struct {
	skill       Skill
	directory   string
	files       []string
	read        func(file string) ([]byte, error)
	frontmatter map[string]any
	name        string
	uri         string
}

// loadSkill reads a skill's files and frontmatter, and checks them.
func loadSkill(ctx context.Context, skill Skill) (*loadedSkill, error) {
	loaded := &loadedSkill{skill: skill}

	switch inline := skill.(type) {
	case interface{ contents() map[string][]byte }:
		contents := inline.contents()
		size := 0
		for name, data := range contents {
			loaded.files = append(loaded.files, name)
			size += len(data)
		}
		loaded.directory = skill.Path()
		if len(contents) > MaxSkillFiles || size > MaxSkillSize {
			return nil, fmt.Errorf("the skill [%s] must not contain more than %d files or %d MiB", loaded.directory, MaxSkillFiles, MaxSkillSize>>20)
		}
		sort.Strings(loaded.files)
		loaded.read = func(file string) ([]byte, error) {
			if data, ok := contents[file]; ok {
				return data, nil
			}
			return nil, fmt.Errorf("the skill file [%s] is not readable", file)
		}
	default:
		fsys, dir := skillFS(ctx, skill)
		loaded.directory = dir
		files, err := skillFiles(fsys, dir)
		if err != nil {
			return nil, err
		}
		loaded.files = files
		loaded.read = func(file string) ([]byte, error) {
			if !slices.Contains(files, file) {
				return nil, fmt.Errorf("the skill file [%s] is not readable", file)
			}
			data, err := fs.ReadFile(fsys, path.Join(dir, file))
			if err != nil || len(data) > MaxSkillSize {
				return nil, fmt.Errorf("the skill file [%s] is not readable", file)
			}
			return data, nil
		}
	}

	if !slices.Contains(loaded.files, "SKILL.md") {
		return nil, fmt.Errorf("the skill [%s] has no SKILL.md", loaded.directory)
	}
	contents, err := loaded.read("SKILL.md")
	if err != nil {
		return nil, err
	}
	if loaded.frontmatter, err = parseFrontmatter(string(contents)); err != nil {
		return nil, fmt.Errorf("the skill [%s] has an invalid SKILL.md frontmatter: %w", loaded.directory, err)
	}
	if err := checkFrontmatter(loaded.frontmatter); err != nil {
		return nil, fmt.Errorf("the skill [%s] has an invalid SKILL.md frontmatter: %w", loaded.directory, err)
	}
	loaded.name = loaded.frontmatter["name"].(string)
	if base := path.Base(filepath.ToSlash(strings.TrimRight(loaded.directory, `/\`))); loaded.name != base {
		return nil, fmt.Errorf("the skill name [%s] must match its directory [%s]", loaded.name, loaded.directory)
	}

	loaded.uri = "skill://" + rawURLEncode(loaded.name) + "/SKILL.md"
	if custom, ok := skill.(interface{ URI() string }); ok {
		loaded.uri = custom.URI()
	}
	base, isSkill := strings.CutSuffix(loaded.uri, "/SKILL.md")
	if decoded, err := urlDecode(path.Base(base)); !isSkill || err != nil || decoded != loaded.name {
		return nil, fmt.Errorf("the skill URI [%s] must end with [/%s/SKILL.md]", loaded.uri, loaded.name)
	}

	return loaded, nil
}

// skillFS is the file system a skill's directory is in, and the directory
// within it.
func skillFS(ctx context.Context, skill Skill) (fs.FS, string) {
	dir := strings.TrimRight(skill.Path(), `/\`)
	if embedded, ok := skill.(interface{ FS() fs.FS }); ok {
		return embedded.FS(), path.Clean(filepath.ToSlash(dir))
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(config.From(ctx).App.BasePath, "resources", dir)
	}

	return os.DirFS(filepath.Dir(dir)), filepath.Base(dir)
}

// skillFiles lists a skill's files, sorted, skipping hidden files and
// symbolic links.
func skillFiles(fsys fs.FS, dir string) ([]string, error) {
	if info, err := fs.Stat(fsys, dir); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("the skill directory [%s] does not exist", dir)
	}

	var files []string
	var size int64
	err := fs.WalkDir(fsys, dir, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name != dir && strings.HasPrefix(entry.Name(), ".") {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		files = append(files, strings.TrimPrefix(name, dir+"/"))
		size += info.Size()
		if len(files) > MaxSkillFiles || size > MaxSkillSize {
			return fmt.Errorf("the skill [%s] must not contain more than %d files or %d MiB", dir, MaxSkillFiles, MaxSkillSize>>20)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(files)

	return files, nil
}

var skillName = regexp.MustCompile(`^[\p{Ll}\p{Lo}\p{N}]+(?:-[\p{Ll}\p{Lo}\p{N}]+)*$`)

// checkFrontmatter checks the fields the skills extension defines.
func checkFrontmatter(frontmatter map[string]any) error {
	var problems []string
	name, ok := frontmatter["name"].(string)
	switch {
	case !ok || name == "":
		problems = append(problems, "The name field is required and must be a string.")
	case utf8.RuneCountInString(name) > 64:
		problems = append(problems, "The name field must not be greater than 64 characters.")
	case !skillName.MatchString(name):
		problems = append(problems, "The name field must be lowercase words separated by single hyphens.")
	}
	description, ok := frontmatter["description"].(string)
	switch {
	case !ok || description == "":
		problems = append(problems, "The description field is required and must be a string.")
	case utf8.RuneCountInString(description) > 1024:
		problems = append(problems, "The description field must not be greater than 1024 characters.")
	}
	if compatibility, present := frontmatter["compatibility"]; present {
		if text, ok := compatibility.(string); !ok || utf8.RuneCountInString(text) > 500 {
			problems = append(problems, "The compatibility field must be a string of at most 500 characters.")
		}
	}
	if metadata, present := frontmatter["metadata"]; present {
		entries, ok := metadata.(map[string]any)
		if !ok {
			problems = append(problems, "The metadata field must be a mapping.")
		}
		for key, value := range entries {
			if _, ok := value.(string); !ok {
				problems = append(problems, fmt.Sprintf("The metadata.%s field must be a string.", key))
			}
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return errors.New(strings.Join(problems, " "))
	}

	return nil
}

// fileURI is the URI of a file of the skill.
func (s *loadedSkill) fileURI(file string) string {
	segments := strings.Split(file, "/")
	for i, segment := range segments {
		segments[i] = rawURLEncode(segment)
	}

	return strings.TrimSuffix(s.uri, "SKILL.md") + strings.Join(segments, "/")
}

// fileAt is the file a URI names, if it's one of the skill's.
func (s *loadedSkill) fileAt(uri string) (string, bool) {
	base, err := urlDecode(strings.TrimSuffix(s.uri, "SKILL.md"))
	if err != nil {
		return "", false
	}
	decoded, err := urlDecode(uri)
	if err != nil {
		return "", false
	}
	file, ok := strings.CutPrefix(decoded, base)
	if !ok || !slices.Contains(s.files, file) {
		return "", false
	}

	return file, true
}

// message is the skill as skills/list and skills/get describe it.
func (s *loadedSkill) message() (message, error) {
	resources := make([]message, 0, len(s.files))
	for _, file := range s.files {
		data, err := s.read(file)
		if err != nil {
			return nil, err
		}
		digest := sha256.Sum256(data)
		resources = append(resources, message{
			"uri":    s.fileURI(file),
			"digest": "sha256:" + hex.EncodeToString(digest[:]),
			"size":   len(data),
		})
	}

	return message{"uri": s.uri, "frontmatter": s.frontmatter, "resources": resources}, nil
}

// resourceDefinition is a file of the skill as resources/list shows it.
func (s *loadedSkill) resourceDefinition(file string) message {
	definition := message{
		"uri":      s.fileURI(file),
		"name":     file,
		"title":    file,
		"mimeType": skillMimeType(file),
	}
	if file == "SKILL.md" {
		definition["name"], definition["title"] = s.name, s.name
		definition["description"] = s.frontmatter["description"]
	} else {
		definition["description"] = fmt.Sprintf("The [%s] file of the [%s] skill.", file, s.name)
	}

	return definition
}

// skillMimeTypes are the types of the files skills hold most often, which
// the operating system's tables may not know.
var skillMimeTypes = map[string]string{
	".md":       "text/markdown",
	".markdown": "text/markdown",
	".txt":      "text/plain",
	".py":       "text/x-python",
	".sh":       "application/x-sh",
	".json":     "application/json",
	".yaml":     "application/yaml",
	".yml":      "application/yaml",
	".html":     "text/html",
	".csv":      "text/csv",
	".js":       "text/javascript",
	".ts":       "application/typescript",
	".png":      "image/png",
	".jpg":      "image/jpeg",
	".jpeg":     "image/jpeg",
	".gif":      "image/gif",
	".svg":      "image/svg+xml",
	".pdf":      "application/pdf",
}

func skillMimeType(file string) string {
	extension := strings.ToLower(path.Ext(file))
	if known, ok := skillMimeTypes[extension]; ok {
		return known
	}
	if guessed := mime.TypeByExtension(extension); guessed != "" {
		kind, _, _ := strings.Cut(guessed, ";")
		return kind
	}

	return "application/octet-stream"
}

// hasSkills reports whether the server offers skills: registered ones, or
// ones it builds for each request.
func (s *Server) hasSkills() bool {
	return len(s.Skills) > 0 || s.SkillsFor != nil
}

// skillsFor is Skills and the skills SkillsFor builds for r.
func (s *Server) skillsFor(ctx context.Context, r *Request) []Skill {
	if s.SkillsFor == nil {
		return s.Skills
	}
	built, err := s.SkillsFor(r)
	if err != nil {
		laravel.Report(ctx, fmt.Errorf("mcp: building the request's skills: %w", err))

		return s.Skills
	}

	return append(slices.Clip(s.Skills), built...)
}

// skills are the skills offered to the caller of r, each loaded once. A
// skill that can't be loaded, or whose URI another skill has, is reported
// and left out.
func (s *Server) skills(ctx context.Context, r *Request) []*loadedSkill {
	var loaded []*loadedSkill
	seen := map[string]bool{}
	for _, skill := range s.skillsFor(ctx, r) {
		if !offered(skill, r) {
			continue
		}
		each, err := loadSkill(ctx, skill)
		if err == nil && seen[each.uri] {
			err = fmt.Errorf("the skill URI [%s] is already registered", each.uri)
		}
		if err != nil {
			laravel.Report(ctx, fmt.Errorf("mcp: %w", err))
			continue
		}
		seen[each.uri] = true
		loaded = append(loaded, each)
	}

	return loaded
}

func (s *Server) listSkills(ctx context.Context, in incoming, c call) (message, *RPCError) {
	r := s.request(ctx, in, c, nil)
	var skills []message
	for _, skill := range s.skills(ctx, r) {
		described, err := skill.message()
		if err != nil {
			laravel.Report(ctx, fmt.Errorf("mcp: %w", err))
			continue
		}
		skills = append(skills, described)
	}

	return s.paginate(in, "skills", skills)
}

func (s *Server) getSkill(ctx context.Context, in incoming, c call) (message, *RPCError) {
	uri, _ := in.params["uri"].(string)
	r := s.request(ctx, in, c, nil)
	for _, skill := range s.skills(ctx, r) {
		if skill.uri != uri {
			continue
		}
		described, err := skill.message()
		if err != nil {
			return nil, rpcError(ctx, err)
		}
		return message{"skill": described}, nil
	}

	return nil, invalidParams("The [uri] parameter must be the URI of a registered skill.")
}

// skillFileAt finds the skill file at uri, offered to the caller of r.
func (s *Server) skillFileAt(ctx context.Context, uri string, r *Request) (*loadedSkill, string, bool) {
	if !s.hasSkills() {
		return nil, "", false
	}
	for _, skill := range s.skills(ctx, r) {
		if file, ok := skill.fileAt(uri); ok {
			return skill, file, true
		}
	}

	return nil, "", false
}

// readSkillFile answers resources/read for a file of a skill: text when
// it's UTF-8, base64 otherwise.
func readSkillFile(skill *loadedSkill, file, uri string) (message, *RPCError) {
	data, err := skill.read(file)
	if err != nil {
		return nil, invalidParams("Resource [%s] not found.", uri)
	}
	content := BlobContent(data)
	if utf8.Valid(data) {
		content = TextContent(string(data))
	}

	return message{"contents": []message{content.resourceContents(uri, skillMimeType(file))}}, nil
}

// rawURLEncode percent-encodes everything but letters, digits, and -_.~, as
// PHP's rawurlencode does.
func rawURLEncode(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		c := text[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}

	return b.String()
}

// urlDecode decodes percent escapes, leaving + as it is.
func urlDecode(text string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		if text[i] != '%' {
			b.WriteByte(text[i])
			continue
		}
		if i+2 >= len(text) {
			return "", fmt.Errorf("a percent escape is cut short")
		}
		value, err := strconv.ParseUint(text[i+1:i+3], 16, 8)
		if err != nil {
			return "", err
		}
		b.WriteByte(byte(value))
		i += 2
	}

	return b.String(), nil
}
