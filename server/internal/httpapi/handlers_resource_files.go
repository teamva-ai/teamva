package httpapi

import (
	"errors"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/teamva-ai/teamva/server/internal/domain"
)

type ResourceFileEntry struct {
	Name        string    `json:"name"`
	Path        string    `json:"path"`
	IsDir       bool      `json:"is_dir"`
	Size        int64     `json:"size"`
	ModTime     time.Time `json:"mod_time"`
	MimeType    string    `json:"mime_type,omitempty"`
	PreviewKind string    `json:"preview_kind,omitempty"`
}

type ResourceFileTree struct {
	ResourceID string              `json:"resource_id"`
	Path       string              `json:"path"`
	Entries    []ResourceFileEntry `json:"entries"`
}

type ProjectFileSearchHit struct {
	ResourceID   string `json:"resource_id"`
	ResourceName string `json:"resource_name"`
	RelPath      string `json:"rel_path"`
	FullPath     string `json:"full_path"`
	IsDir        bool   `json:"is_dir"`
}

var ignoredSearchDirs = map[string]bool{
	".git": true, "node_modules": true, "dist": true, "build": true,
	".next": true, "target": true, "vendor": true, "__pycache__": true,
	".venv": true, ".cache": true, ".svelte-kit": true,
}

func isAllowedEnvTemplate(lowerName string) bool {
	return lowerName == ".env.example" || lowerName == ".env.sample" || lowerName == ".env.template" ||
		lowerName == ".dev.vars.example" || lowerName == ".dev.vars.sample" || lowerName == ".dev.vars.template"
}

func isBlockedResourceSegment(segment string) bool {
	lower := strings.ToLower(strings.TrimSpace(segment))
	if lower == "" {
		return false
	}
	if lower == ".git" {
		return true
	}
	if lower == ".env" || (strings.HasPrefix(lower, ".env.") && !isAllowedEnvTemplate(lower)) {
		return true
	}
	if lower == ".dev.vars" || (strings.HasPrefix(lower, ".dev.vars.") && !isAllowedEnvTemplate(lower)) {
		return true
	}
	return false
}

func isBlockedResourceRelPath(relSlash string) bool {
	for _, seg := range strings.Split(strings.ReplaceAll(relSlash, "\\", "/"), "/") {
		if isBlockedResourceSegment(seg) {
			return true
		}
	}
	return false
}

// searchProjectFiles walks local directory resources in a project and returns
// fuzzy-matched file/folder paths for the composer #file picker.
func (a *API) searchProjectFiles(c *gin.Context) {
	userID := authenticatedUser(c).ID
	project, err := a.store.GetProject(c.Request.Context(), userID, c.Param("project_id"))
	if err != nil {
		respondError(c, err)
		return
	}
	resources, err := a.store.ListResources(c.Request.Context(), userID, project.ID)
	if err != nil {
		respondError(c, err)
		return
	}
	query := strings.ToLower(strings.TrimSpace(c.Query("q")))
	issueID := strings.TrimSpace(c.Query("issue_id"))
	var worktreeOverrides map[string]string
	if issueID != "" {
		if iss, issErr := a.store.GetIssue(c.Request.Context(), userID, issueID); issErr == nil && iss.ProjectID == project.ID && iss.WorktreeHint {
			if resolver, ok := a.runtime.(interface {
				ResolveIssueWorktreePaths(string) map[string]string
			}); ok && resolver != nil {
				worktreeOverrides = resolver.ResolveIssueWorktreePaths(iss.ID)
			}
		}
	}
	maxResults := 30
	if rawLimit := strings.TrimSpace(c.Query("limit")); rawLimit != "" {
		parsedLimit, limitErr := strconv.Atoi(rawLimit)
		if limitErr != nil || parsedLimit <= 0 {
			respondError(c, domain.Invalid("limit must be a positive integer"))
			return
		}
		if parsedLimit > 100 {
			parsedLimit = 100
		}
		maxResults = parsedLimit
	}
	includeDirs := c.Query("include_dirs") == "1"
	const maxWalked = 4000
	deadline := time.Now().Add(250 * time.Millisecond)

	hits := make([]ProjectFileSearchHit, 0, maxResults)
	walked := 0
	for _, res := range resources {
		if res.Kind != "code_directory" && res.Kind != "document_directory" {
			continue
		}
		root := strings.TrimSpace(res.Path)
		if root == "" {
			continue
		}
		canonicalRoot, evalErr := filepath.EvalSymlinks(root)
		if evalErr != nil {
			continue
		}
		if wtRoot, hasWT := worktreeOverrides[canonicalRoot]; hasWT {
			if evalWT, wtErr := filepath.EvalSymlinks(wtRoot); wtErr == nil {
				canonicalRoot = evalWT
			}
		}
		info, statErr := os.Stat(canonicalRoot)
		if statErr != nil || !info.IsDir() {
			continue
		}
		_ = filepath.WalkDir(canonicalRoot, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if path == canonicalRoot {
				return nil
			}
			if d.IsDir() && (ignoredSearchDirs[d.Name()] || isBlockedResourceSegment(d.Name())) {
				return filepath.SkipDir
			}
			walked++
			if walked > maxWalked || time.Now().After(deadline) || len(hits) >= maxResults {
				return filepath.SkipAll
			}
			rel, relErr := filepath.Rel(canonicalRoot, path)
			if relErr != nil {
				return nil
			}
			relSlash := filepath.ToSlash(rel)
			if isBlockedResourceRelPath(relSlash) {
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				resolved, _, confinedErr := resolveConfinedPath(canonicalRoot, relSlash)
				if confinedErr != nil {
					return nil
				}
				st, stErr := os.Stat(resolved)
				if stErr != nil || (st.IsDir() && !includeDirs) {
					return nil
				}
			} else if d.IsDir() && !includeDirs {
				return nil
			}
			if query != "" && !strings.Contains(strings.ToLower(relSlash), query) {
				return nil
			}
			hits = append(hits, ProjectFileSearchHit{
				ResourceID:   res.ID,
				ResourceName: res.Name,
				RelPath:      relSlash,
				FullPath:     path,
				IsDir:        d.IsDir(),
			})
			return nil
		})
		if len(hits) >= maxResults || walked > maxWalked || time.Now().After(deadline) {
			break
		}
	}
	respond(c, http.StatusOK, gin.H{"items": hits}, 0)
}

func (a *API) resolveLocalDirectoryResource(c *gin.Context) (string, *domain.ProjectResource, error) {
	userID := authenticatedUser(c).ID
	project, err := a.store.GetProject(c.Request.Context(), userID, c.Param("project_id"))
	if err != nil {
		return "", nil, err
	}
	items, err := a.store.ListResources(c.Request.Context(), userID, project.ID)
	if err != nil {
		return "", nil, err
	}
	resourceID := c.Param("resource_id")
	for i := range items {
		if items[i].ID == resourceID {
			res := &items[i]
			if res.Kind != "code_directory" && res.Kind != "document_directory" {
				return "", nil, domain.Invalid("Only local directory resources support file browsing")
			}
			root := strings.TrimSpace(res.Path)
			if root == "" {
				return "", nil, domain.Invalid("Resource local path is empty")
			}
			canonicalRoot, evalErr := filepath.EvalSymlinks(root)
			if evalErr != nil {
				return "", nil, domain.NotFound("Resource directory", resourceID)
			}
			info, statErr := os.Stat(canonicalRoot)
			if statErr != nil || !info.IsDir() {
				return "", nil, domain.NotFound("Resource directory", resourceID)
			}
			return canonicalRoot, res, nil
		}
	}
	return "", nil, domain.NotFound("Resource", resourceID)
}

// resolveConfinedPath resolves a slash-separated relative path inside root and
// rejects any traversal or symlink escape outside root.
func resolveConfinedPath(root, rel string) (string, string, error) {
	trimmed := strings.TrimSpace(strings.ReplaceAll(rel, "\\", "/"))
	if strings.ContainsRune(trimmed, '\x00') {
		return "", "", domain.Invalid("Invalid path")
	}
	if strings.HasPrefix(trimmed, "/") {
		return "", "", domain.Invalid("Path must be relative to the resource root")
	}
	cleaned := filepath.Clean(filepath.FromSlash(trimmed))
	if cleaned == "." {
		return root, "", nil
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", "", domain.Invalid("Path escapes the resource root")
	}
	if isBlockedResourceRelPath(filepath.ToSlash(cleaned)) {
		return "", "", domain.Forbidden("forbidden_path", "Access to .git or secret environment files is forbidden")
	}
	joined := filepath.Join(root, cleaned)
	resolved, err := filepath.EvalSymlinks(joined)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", "", domain.NotFound("File", trimmed)
		}
		return "", "", domain.Invalid("Unable to resolve file path")
	}
	relCheck, err := filepath.Rel(root, resolved)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", "", domain.Invalid("Path escapes the resource root")
	}
	if relCheck == "." {
		return resolved, "", nil
	}
	relSlash := filepath.ToSlash(relCheck)
	if isBlockedResourceRelPath(relSlash) {
		return "", "", domain.Forbidden("forbidden_path", "Access to .git or secret environment files is forbidden")
	}
	return resolved, relSlash, nil
}

func (a *API) listResourceFiles(c *gin.Context) {
	root, res, err := a.resolveLocalDirectoryResource(c)
	if err != nil {
		respondError(c, err)
		return
	}
	dirPath, relPath, err := resolveConfinedPath(root, c.Query("path"))
	if err != nil {
		respondError(c, err)
		return
	}
	info, err := os.Stat(dirPath)
	if err != nil || !info.IsDir() {
		respondError(c, domain.Invalid("Target path is not a directory"))
		return
	}
	dirEntries, err := os.ReadDir(dirPath)
	if err != nil {
		respondError(c, err)
		return
	}
	const maxResourceFileEntries = 2000
	ctx := c.Request.Context()
	entries := make([]ResourceFileEntry, 0, min(len(dirEntries), maxResourceFileEntries))
	for _, entry := range dirEntries {
		if ctx.Err() != nil {
			return
		}
		if len(entries) >= maxResourceFileEntries {
			break
		}
		name := entry.Name()
		if isBlockedResourceSegment(name) {
			continue
		}
		entryRel := name
		if relPath != "" {
			entryRel = relPath + "/" + name
		}
		// Skip symlinks that escape the resource root.
		resolved, _, confinedErr := resolveConfinedPath(root, entryRel)
		if confinedErr != nil {
			continue
		}
		st, statErr := os.Stat(resolved)
		if statErr != nil {
			continue
		}
		item := ResourceFileEntry{
			Name:    name,
			Path:    entryRel,
			IsDir:   st.IsDir(),
			Size:    st.Size(),
			ModTime: st.ModTime().UTC(),
		}
		if !st.IsDir() {
			mimeType, kind := classifyResourceFile(name)
			item.MimeType = mimeType
			item.PreviewKind = kind
		}
		entries = append(entries, item)
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	respond(c, http.StatusOK, ResourceFileTree{
		ResourceID: res.ID,
		Path:       relPath,
		Entries:    entries,
	}, 0)
}

func (a *API) serveResourceFile(c *gin.Context) {
	root, _, err := a.resolveLocalDirectoryResource(c)
	if err != nil {
		respondError(c, err)
		return
	}
	filePath, relPath, err := resolveConfinedPath(root, c.Query("path"))
	if err != nil {
		respondError(c, err)
		return
	}
	if relPath == "" {
		respondError(c, domain.Invalid("File path is required"))
		return
	}
	// Check file type before os.Open so FIFOs or device nodes cannot block open.
	lstatInfo, lstatErr := os.Lstat(filePath)
	if lstatErr != nil {
		if errors.Is(lstatErr, os.ErrNotExist) {
			respondError(c, domain.NotFound("File", relPath))
			return
		}
		respondError(c, domain.Invalid("Unable to inspect file"))
		return
	}
	if lstatInfo.IsDir() {
		respondError(c, domain.Invalid("Target path is a directory, not a file"))
		return
	}
	if !lstatInfo.Mode().IsRegular() {
		respondError(c, domain.Forbidden("forbidden_file_type", "Only regular files can be served"))
		return
	}
	file, err := os.Open(filePath)
	if err != nil {
		respondError(c, domain.NotFound("File", relPath))
		return
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil || info.IsDir() {
		respondError(c, domain.Invalid("Target path is a directory, not a file"))
		return
	}
	if !info.Mode().IsRegular() {
		respondError(c, domain.Forbidden("forbidden_file_type", "Only regular files can be served"))
		return
	}

	mimeType, _ := classifyResourceFile(info.Name())
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Cache-Control", "private, max-age=60")
	lowerMime := strings.ToLower(mimeType)
	if strings.HasPrefix(lowerMime, "image/svg") ||
		strings.HasPrefix(lowerMime, "text/html") ||
		strings.HasPrefix(lowerMime, "application/xhtml") ||
		strings.HasPrefix(lowerMime, "application/xml") ||
		strings.HasPrefix(lowerMime, "text/xml") {
		c.Header("Content-Security-Policy", "sandbox")
	}
	if c.Query("download") == "1" {
		c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": info.Name()}))
	}
	c.Header("Content-Type", mimeType)
	// http.ServeContent natively supports Range requests for MP4/MP3 streaming
	// and works cleanly through both direct HTTP and the E2E relay tunnel.
	http.ServeContent(c.Writer, c.Request, info.Name(), info.ModTime(), file)
}

func classifyResourceFile(name string) (mimeType string, previewKind string) {
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".png":
		return "image/png", "image"
	case ".jpg", ".jpeg":
		return "image/jpeg", "image"
	case ".gif":
		return "image/gif", "image"
	case ".webp":
		return "image/webp", "image"
	case ".bmp":
		return "image/bmp", "image"
	case ".ico":
		return "image/x-icon", "image"
	case ".avif":
		return "image/avif", "image"
	case ".svg":
		return "image/svg+xml", "image"
	case ".mp4", ".m4v":
		return "video/mp4", "video"
	case ".webm":
		return "video/webm", "video"
	case ".mov":
		return "video/quicktime", "video"
	case ".mp3":
		return "audio/mpeg", "audio"
	case ".wav":
		return "audio/wav", "audio"
	case ".ogg":
		return "audio/ogg", "audio"
	case ".m4a":
		return "audio/mp4", "audio"
	case ".flac":
		return "audio/flac", "audio"
	case ".aac":
		return "audio/aac", "audio"
	case ".pdf":
		return "application/pdf", "pdf"
	case ".md", ".markdown", ".txt", ".log", ".csv", ".env", ".gitignore", ".editorconfig":
		return "text/plain; charset=utf-8", "text"
	case ".go", ".rs", ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".svelte", ".vue",
		".py", ".rb", ".java", ".kt", ".swift", ".c", ".h", ".cpp", ".hpp", ".cs", ".php",
		".sh", ".bash", ".zsh", ".ps1", ".sql", ".json", ".yaml", ".yml", ".toml", ".xml",
		".html", ".htm", ".xhtml", ".xht", ".css", ".scss", ".less", ".dockerfile", ".makefile":
		return "text/plain; charset=utf-8", "code"
	}
	base := strings.ToLower(filepath.Base(name))
	switch base {
	case "dockerfile", "makefile", "license", "notice", "readme", "version":
		return "text/plain; charset=utf-8", "text"
	}
	if detected := mime.TypeByExtension(ext); detected != "" {
		if strings.HasPrefix(detected, "image/") {
			return detected, "image"
		}
		if strings.HasPrefix(detected, "video/") {
			return detected, "video"
		}
		if strings.HasPrefix(detected, "audio/") {
			return detected, "audio"
		}
		if strings.HasPrefix(detected, "text/") {
			return detected, "text"
		}
		return detected, "binary"
	}
	return "application/octet-stream", "binary"
}
