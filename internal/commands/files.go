package commands

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/basecamp/basecamp-sdk/go/pkg/basecamp"
	"github.com/spf13/cobra"

	"github.com/basecamp/basecamp-cli/internal/appctx"
	"github.com/basecamp/basecamp-cli/internal/hostutil"
	"github.com/basecamp/basecamp-cli/internal/output"
	"github.com/basecamp/basecamp-cli/internal/richtext"
	"github.com/basecamp/basecamp-cli/internal/urlarg"
)

// NewFilesCmd creates the files command group.
func NewFilesCmd() *cobra.Command {
	var project string
	var vaultID string

	cmd := &cobra.Command{
		Use:     "files",
		Aliases: []string{"file"},
		Short:   "Manage Docs & Files",
		Long: `Manage Docs & Files.

Each project has a root folder containing documents, uploads, cloud files,
Google documents, and subfolders.`,
		Annotations: map[string]string{"agent_notes": "files is the unified view — use uploads, docs, folders for type-specific listing\ncloud files and Google documents are listed only by files list, one folder at a time\nshow and update take any item's ID; to edit a document: files show <id> --json, then files update <id> --content - --content-version <content_version> with the new content on stdin\n--vault <id> filters to contents of a specific folder\nDocument content and upload descriptions are Markdown by default; --format html skips Markdown conversion (local images are still resolved)\nCross-project: basecamp recordings documents --json or basecamp recordings uploads --json"},
	}

	cmd.PersistentFlags().StringVarP(&project, "project", "p", "", "Project ID or name")
	cmd.PersistentFlags().StringVar(&project, "in", "", "Project ID (alias for --project)")
	cmd.PersistentFlags().StringVar(&vaultID, "vault", "", "Folder ID (default: root)")
	cmd.PersistentFlags().StringVar(&vaultID, "folder", "", "Folder ID (alias for --vault)")

	cmd.AddCommand(
		newFilesListCmd(&project, &vaultID),
		newFoldersCmd(&project, &vaultID),
		newUploadsCmd(&project, &vaultID),
		newDocsCmd(&project, &vaultID),
		newFilesShowCmd(),
		newFilesVersionsCmd(&project),
		newFilesReplaceCmd(&project),
		newFilesUpdateCmd(&project),
		newFilesMoveCmd(),
		newFilesCopyCmd(),
		newFilesDownloadCmd(&project),
		newRecordableTrashCmd("file"),
		newRecordableArchiveCmd("file"),
		newRecordableRestoreCmd("file"),
	)

	return cmd
}

// NewVaultsCmd creates the vaults/folders command alias.
func NewVaultsCmd() *cobra.Command {
	cmd := NewFilesCmd()
	cmd.Use = "vaults"
	cmd.Aliases = []string{"vault", "folders"}
	cmd.Short = "Manage folders (alias for files)"
	return cmd
}

// NewDocsCmd creates the docs command alias.
func NewDocsCmd() *cobra.Command {
	cmd := NewFilesCmd()
	cmd.Use = "docs"
	cmd.Aliases = []string{"documents"}
	cmd.Short = "Manage documents (alias for files)"
	return cmd
}

// NewUploadsCmd creates the top-level uploads command.
func NewUploadsCmd() *cobra.Command {
	var project string
	var vaultID string

	cmd := &cobra.Command{
		Use:   "uploads",
		Short: "Manage uploaded files",
		Long:  "List, show, upload, move and copy files in a project's Docs & Files area.",
	}

	cmd.PersistentFlags().StringVarP(&project, "project", "p", "", "Project ID or name")
	cmd.PersistentFlags().StringVar(&project, "in", "", "Project ID (alias for --project)")
	cmd.PersistentFlags().StringVar(&vaultID, "vault", "", "Folder ID (default: root)")
	cmd.PersistentFlags().StringVar(&vaultID, "folder", "", "Folder ID (alias for --vault)")

	cmd.AddCommand(
		newUploadsListCmd(&project, &vaultID),
		newUploadsCreateCmd(&project, &vaultID),
		newFilesShowCmd(),
		newFilesMoveCmd(),
		newFilesCopyCmd(),
	)

	return cmd
}

// filesAccountWideKinds is the accepted --kind vocabulary, in the order the
// usage error lists it. It mirrors EverythingFilesOptions.Kind.
var filesAccountWideKinds = []string{"all", "images", "pdfs", "documents", "videos"}

const filesKindDocuments = "documents"

// The three group spellings that reach this leaf. `vaults`/`folders` and
// `docs`/`documents` are built from NewFilesCmd, so the leaf is shared and the
// group's own name is the only thing that says which listing the user asked
// for.
const (
	filesGroupFiles = iota
	filesGroupFolders
	filesGroupDocuments
)

// filesGroupSpelling reports which group noun invoked this list command. Name()
// returns the group's canonical Use rather than the alias typed, so `folders`
// and `vault` both resolve through `vaults`.
func filesGroupSpelling(cmd *cobra.Command) int {
	parent := cmd.Parent()
	if parent == nil {
		return filesGroupFiles
	}
	switch parent.Name() {
	case "vaults":
		return filesGroupFolders
	case "docs":
		return filesGroupDocuments
	default:
		return filesGroupFiles
	}
}

func newFilesListCmd(project, vaultID *string) *cobra.Command {
	var allProjects bool
	var kind string
	var people []string
	var limit, page int
	var all bool

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List all items in a folder",
		Long: `List all folders, documents, uploads, cloud files, and Google documents in a
folder.

With no project in scope, lists every file across all accessible projects
instead of asking which project to use. Pass --all-projects to list
account-wide even when a project is configured. The account-wide listing has no
cloud files or Google documents.

--kind and --person filter the account-wide listing only; the project-scoped
folder listing has no equivalent for them.

--limit/--page/--all page through the account-wide listing, which returns
the first 100 files by default. A project's folder listing always
returns everything in the folder, so it rejects all three.`,
		Example: `  basecamp files list --in my-project
  basecamp files list --all-projects --kind images
  basecamp files list --all-projects --person me
  basecamp files list --all-projects --limit 500`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runFilesList(cmd, *project, *vaultID, allProjects, kind, people, limit, page, all)
		},
	}

	cmd.Flags().BoolVar(&allProjects, "all-projects", false, "List files across every accessible project")
	cmd.Flags().StringVar(&kind, "kind", "", fmt.Sprintf("Account-wide only: filter by file kind (%s)", strings.Join(filesAccountWideKinds, ", ")))
	cmd.Flags().StringArrayVar(&people, "person", nil, "Account-wide only: filter by creator (name, email, ID, or \"me\"; repeatable)")
	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "Account-wide only: maximum files to fetch (0 = default 100)")
	cmd.Flags().IntVar(&page, "page", 0, "Account-wide only: fetch a single page (use --all for everything)")
	cmd.Flags().BoolVar(&all, "all", false, "Account-wide only: fetch every page")

	return cmd
}

func runFilesList(cmd *cobra.Command, project, vaultID string, allProjects bool, kind string, people []string, limit, page int, all bool) error {
	app := appctx.FromContext(cmd.Context())

	// Scope is settled before any scope-specific validation, and an explicit
	// project counts whether it arrived after the group noun or at the root.
	explicitProject := project != "" || app.Flags.Project != ""
	if allProjects && explicitProject {
		return output.ErrUsageHint(
			"--all-projects conflicts with --project/--in",
			"Drop --all-projects to list that project's folder, or drop --project/--in to list every project.",
		)
	}

	// Resolve account (enables interactive prompt if needed)
	if err := ensureAccount(cmd, app); err != nil {
		return err
	}

	// --all-projects overrides a configured project; otherwise a project from
	// any layer keeps the folder listing. With nothing to scope to, list
	// account-wide rather than prompting.
	if allProjects || !projectKnown(app, project) {
		return runFilesListAccountWide(cmd, app, vaultID, kind, people, limit, page, all)
	}

	// A project's folder listing merges one call per kind of item, each fetched
	// in full, so there is no page number to thread. Accepting a cap here and
	// ignoring it is the defect these scope rules exist to prevent.
	if err := rejectScopedPaginationFlags(cmd, "a project's folder listing",
		"Drop --project/--in (and pass --all-projects if a project is configured) to page through files across every project."); err != nil {
		return err
	}

	// The account-wide filters have no project-scoped equivalent, so a project
	// in scope rejects them instead of quietly dropping them. Detection is by
	// flag presence, not by value: --kind "" is still the user asking for a
	// filter, and dropping it because the value is empty is the same silent
	// ignore as dropping it because a project is set.
	if cmd.Flags().Changed("kind") {
		return output.ErrUsageHint(
			"--kind only applies to the account-wide file listing",
			"A project's folder listing has no kind filter. Drop --project/--in (and pass --all-projects if a project is configured) to filter across every project.",
		)
	}
	if len(people) > 0 {
		return output.ErrUsageHint(
			"--person only applies to the account-wide file listing",
			"A project's folder listing has no creator filter. Drop --project/--in (and pass --all-projects if a project is configured) to filter across every project.",
		)
	}

	// Resolve project from CLI flags and config
	projectID := project
	if projectID == "" {
		projectID = app.Flags.Project
	}
	if projectID == "" {
		projectID = app.Config.ProjectID
	}

	resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
	if err != nil {
		return err
	}

	// Get vault ID
	resolvedVaultID := vaultID
	if resolvedVaultID == "" {
		resolvedVaultID, err = getVaultID(cmd, app, &resolvedProjectID)
		if err != nil {
			return err
		}
	}

	vaultIDNum, err := strconv.ParseInt(resolvedVaultID, 10, 64)
	if err != nil {
		return output.ErrUsage("Invalid folder ID")
	}

	// Validate vault exists
	if _, err := app.Account().Vaults().Get(cmd.Context(), vaultIDNum); err != nil {
		return convertSDKError(err)
	}

	// Each kind is best-effort, so one failing doesn't hide the others. The
	// kinds that failed are named in a notice: without it, a folder holding only
	// those reads as empty.
	var unlisted []string

	var folders []basecamp.Vault
	if result, err := app.Account().Vaults().List(cmd.Context(), vaultIDNum, nil); err != nil {
		unlisted = append(unlisted, "folders")
	} else {
		folders = result.Vaults
	}

	var uploads []basecamp.Upload
	if result, err := app.Account().Uploads().List(cmd.Context(), vaultIDNum, nil); err != nil {
		unlisted = append(unlisted, "uploads")
	} else {
		uploads = result.Uploads
	}

	var documents []basecamp.Document
	if result, err := app.Account().Documents().List(cmd.Context(), vaultIDNum, nil); err != nil {
		unlisted = append(unlisted, "documents")
	} else {
		documents = result.Documents
	}

	var cloudFiles []basecamp.CloudFile
	if result, err := app.Account().CloudFiles().List(cmd.Context(), vaultIDNum, nil); err != nil {
		unlisted = append(unlisted, "cloud files")
	} else {
		cloudFiles = result.CloudFiles
	}

	var googleDocuments []basecamp.GoogleDocument
	if result, err := app.Account().GoogleDocuments().List(cmd.Context(), vaultIDNum, nil); err != nil {
		unlisted = append(unlisted, "Google documents")
	} else {
		googleDocuments = result.GoogleDocuments
	}

	// Slim output to id, name, type, size
	type fileListItem struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
		Type string `json:"type"`
		Size string `json:"size,omitempty"`
	}
	var items []fileListItem
	for _, f := range folders {
		items = append(items, fileListItem{ID: f.ID, Name: f.Title, Type: "Folder"})
	}
	for _, u := range uploads {
		items = append(items, fileListItem{ID: u.ID, Name: u.Title, Type: "Upload", Size: humanSize(u.ByteSize)})
	}
	for _, d := range documents {
		items = append(items, fileListItem{ID: d.ID, Name: d.Title, Type: "Document"})
	}
	for _, c := range cloudFiles {
		items = append(items, fileListItem{ID: c.ID, Name: c.Title, Type: "CloudFile"})
	}
	for _, g := range googleDocuments {
		items = append(items, fileListItem{ID: g.ID, Name: g.Title, Type: "GoogleDocument"})
	}

	summary := fmt.Sprintf("%d folders, %d files, %d documents, %d cloud files, %d Google documents",
		len(folders), len(uploads), len(documents), len(cloudFiles), len(googleDocuments))

	respOpts := []output.ResponseOption{
		output.WithSummary(summary),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "show",
				Cmd:         fmt.Sprintf("basecamp files show <id> --in %s", resolvedProjectID),
				Description: "Show item details",
			},
			output.Breadcrumb{
				Action:      "folder",
				Cmd:         fmt.Sprintf("basecamp files folder create <name> --in %s", resolvedProjectID),
				Description: "Create folder",
			},
			output.Breadcrumb{
				Action:      "doc",
				Cmd:         fmt.Sprintf("basecamp files doc create <title> --in %s", resolvedProjectID),
				Description: "Create document",
			},
		),
	}

	if len(unlisted) > 0 {
		respOpts = append(respOpts, output.WithDiagnostic(fmt.Sprintf(
			"This list may be incomplete: Basecamp couldn't list the folder's %s", strings.Join(unlisted, ", "))))
	} else if len(folders)+len(uploads)+len(documents) > 50 {
		// Point large result sets to the subcommands with pagination
		respOpts = append(respOpts, output.WithNotice(
			"For pagination control, use: basecamp files folders, basecamp files uploads, or basecamp files documents",
		))
	}

	return app.OK(items, respOpts...)
}

// runFilesListAccountWide lists every file across all accessible projects.
// The bare files listing has no --limit/--page/--all project-scoped and gains
// none here, so it always follows the Link header across every page.
func runFilesListAccountWide(cmd *cobra.Command, app *appctx.App, vaultID, kind string, people []string, limit, page int, all bool) error {
	if err := rejectAccountWideTodolist(app, "file"); err != nil {
		return err
	}

	// vaults/folders and docs/documents are the same command under different
	// names, but the account-wide feed is not the same listing. It carries
	// Uploads, Documents, and Attachments — no folder variant at all — so the
	// folder spellings would return a listing with none of the thing they are
	// named for. Answer honestly instead, and let the document spellings mean
	// what they say by pinning the kind they already name.
	switch filesGroupSpelling(cmd) {
	case filesGroupFolders:
		return output.ErrUsageHint(
			"folders have no account-wide listing",
			"Folders exist inside one project: basecamp folders list --in <project>. For files across every project: basecamp files list --all-projects")
	case filesGroupDocuments:
		if cmd.Flags().Changed("kind") {
			return output.ErrUsageHint(
				"--kind cannot narrow an account-wide document listing",
				"This command already lists documents. For other kinds: basecamp files list --all-projects --kind <kind>")
		}
		kind = filesKindDocuments
	}
	// --vault/--folder names a folder inside one project. Account-wide has no
	// such container, and ignoring the flag would hand back a listing of
	// something else entirely.
	if vaultID != "" {
		return output.ErrUsageHint(
			"--vault/--folder names a folder inside one project, which an account-wide listing has no equivalent for",
			"Pass --project/--in to list that folder's contents, or drop --vault/--folder to list files across every project.",
		)
	}

	if limit < 0 {
		return output.ErrUsage("--limit must be zero or positive")
	}
	if all && limit > 0 {
		return output.ErrUsage("--all and --limit are mutually exclusive")
	}
	if page > 0 && (all || limit > 0) {
		return output.ErrUsage("--page cannot be combined with --all or --limit")
	}
	if cmd.Flags().Changed("page") && page < 1 {
		return output.ErrUsageHint(
			"--page must be a positive page number",
			"Omit --page, or pass --all, to follow every page")
	}
	if page > math.MaxInt32 {
		return output.ErrUsage("--page is out of range")
	}

	opts, err := filesAccountWideOptions(cmd, app, kind, people)
	if err != nil {
		return err
	}

	fetch := func(p int32) ([]basecamp.EverythingFile, basecamp.ListMeta, error) {
		result, err := app.Account().Everything().Files(cmd.Context(), p, opts)
		if err != nil {
			return nil, basecamp.ListMeta{}, convertSDKError(err)
		}
		return result.Files, result.Meta, nil
	}

	// The default used to follow the Link header across the whole account,
	// which on a large one is both slow and fragile: a single failing page
	// takes down the entire listing, and before these flags existed there was
	// no way to step around it. Bound the default and let --page/--all reach
	// the rest.
	var (
		files  []basecamp.EverythingFile
		meta   basecamp.ListMeta
		capped bool
	)
	if all || page > 0 {
		sdkPage, err := accountWidePage(page, all)
		if err != nil {
			return err
		}
		if files, meta, err = fetch(sdkPage); err != nil {
			return err
		}
	} else {
		effectiveLimit := limit
		if effectiveLimit == 0 {
			effectiveLimit = accountWideDefaultLimit
		}
		if files, capped, meta, err = accountWideCollect(fetch, accountWideFlatCount[basecamp.EverythingFile], effectiveLimit); err != nil {
			return err
		}
		// The walk stops at a page boundary, so trim to the exact cap.
		if len(files) > effectiveLimit {
			files = files[:effectiveLimit]
		}
	}

	// EverythingFile is an all-pointer superset far too wide to render raw, and
	// its bucket is nested, so every consumer but --json and --agent reads the
	// flat rows.
	respOpts := accountWideRespOpts(len(files), "file", "files", meta, limit > 0)
	if notice := accountWideCapNotice(capped, meta, len(files), "files"); notice != "" {
		respOpts = append(respOpts, output.WithNotice(notice))
	}
	respOpts = append(respOpts, output.WithDisplayData(flattenAccountWideFiles(files)))
	respOpts = append(respOpts, output.WithBreadcrumbs(
		output.Breadcrumb{
			Action:      "kind",
			Cmd:         "basecamp files list --all-projects --kind images",
			Description: "Filter by file kind",
		},
		output.Breadcrumb{
			Action:      "project",
			Cmd:         "basecamp files list --in <project>",
			Description: "List one project's folder",
		},
	))

	return app.OK(files, respOpts...)
}

// filesAccountWideOptions validates --kind and resolves --person into the
// creator IDs the files feed filters on.
func filesAccountWideOptions(cmd *cobra.Command, app *appctx.App, kind string, people []string) (*basecamp.EverythingFilesOptions, error) {
	opts := &basecamp.EverythingFilesOptions{}

	// Presence, not value: --kind "" is still the user asking for a filter, and
	// dropping it because the value is empty is a silent ignore. A kind the
	// command pinned for itself (the docs spelling) arrives non-empty with the
	// flag unchanged, so it applies without being re-validated as user input.
	if cmd.Flags().Changed("kind") {
		normalized := strings.ToLower(strings.TrimSpace(kind))
		if !slices.Contains(filesAccountWideKinds, normalized) {
			return nil, output.ErrUsageHint(
				fmt.Sprintf("Invalid --kind value %q", kind),
				fmt.Sprintf("Use one of: %s", strings.Join(filesAccountWideKinds, ", ")),
			)
		}
		opts.Kind = normalized
	} else if kind != "" {
		opts.Kind = kind
	}

	for _, person := range people {
		id, err := resolvePersonRoleID(cmd.Context(), app, person, "Person")
		if err != nil {
			return nil, err
		}
		opts.PeopleIDs = append(opts.PeopleIDs, id)
	}

	return opts, nil
}

// flattenAccountWideFiles reduces the files feed to styled table rows.
// EverythingFile is an all-pointer superset over the Upload, Document, and
// Attachment variants, so every field is nil-checked and an absent one stays
// absent rather than rendering a fabricated zero.
func flattenAccountWideFiles(files []basecamp.EverythingFile) []map[string]any {
	rows := make([]map[string]any, 0, len(files))
	for _, f := range files {
		row := map[string]any{}
		if f.ID != nil {
			row["id"] = *f.ID
		}
		if f.Bucket != nil {
			row["project"] = f.Bucket.Name
		}
		switch {
		case f.Title != nil && *f.Title != "":
			row["name"] = *f.Title
		case f.Filename != nil:
			row["name"] = *f.Filename
		}
		if f.Type != nil {
			row["type"] = *f.Type
		}
		if f.ByteSize != nil {
			row["size"] = humanSize(*f.ByteSize)
		}
		if f.CreatedAt != nil {
			row["created"] = relativeTime(*f.CreatedAt)
		}
		rows = append(rows, row)
	}
	return rows
}

func newFoldersCmd(project, vaultID *string) *cobra.Command {
	var limit int
	var page int
	var all bool

	cmd := &cobra.Command{
		Use:     "folders",
		Aliases: []string{"folder", "vaults", "vault"},
		Short:   "Manage folders",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runFoldersList(cmd, *project, *vaultID, limit, page, all)
		},
	}

	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "Maximum number of folders to fetch (0 = all)")
	cmd.Flags().BoolVar(&all, "all", false, "Fetch all folders (no limit)")
	cmd.Flags().IntVar(&page, "page", 0, "Fetch a single page (use --all for everything)")

	cmd.AddCommand(
		newFoldersListCmd(project, vaultID),
		newFoldersCreateCmd(project, vaultID),
	)
	rejectUnknownFilesSubcommand(cmd)

	return cmd
}

func newFoldersListCmd(project, vaultID *string) *cobra.Command {
	var limit int
	var page int
	var all bool

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List folders in a folder",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runFoldersList(cmd, *project, *vaultID, limit, page, all)
		},
	}

	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "Maximum number of folders to fetch (0 = all)")
	cmd.Flags().BoolVar(&all, "all", false, "Fetch all folders (no limit)")
	cmd.Flags().IntVar(&page, "page", 0, "Fetch a single page (use --all for everything)")

	return cmd
}

func runFoldersList(cmd *cobra.Command, project, vaultID string, limit, page int, all bool) error {
	app := appctx.FromContext(cmd.Context())

	// Validate flag combinations
	if all && limit > 0 {
		return output.ErrUsage("--all and --limit are mutually exclusive")
	}
	if page > 0 && (all || limit > 0) {
		return output.ErrUsage("--page cannot be combined with --all or --limit")
	}
	if page > 1 {
		return output.ErrUsage("only --page 1 is supported; use --all to fetch everything")
	}

	if err := ensureAccount(cmd, app); err != nil {
		return err
	}

	// Resolve project, with interactive fallback
	projectID := project
	if projectID == "" {
		projectID = app.Flags.Project
	}
	if projectID == "" {
		projectID = app.Config.ProjectID
	}
	if projectID == "" {
		if err := ensureProject(cmd, app); err != nil {
			return err
		}
		projectID = app.Config.ProjectID
	}

	resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
	if err != nil {
		return err
	}

	// Get vault ID
	resolvedVaultID := vaultID
	if resolvedVaultID == "" {
		resolvedVaultID, err = getVaultID(cmd, app, &resolvedProjectID)
		if err != nil {
			return err
		}
	}

	vaultIDNum, err := strconv.ParseInt(resolvedVaultID, 10, 64)
	if err != nil {
		return output.ErrUsage("Invalid folder ID")
	}

	// Build pagination options
	opts := &basecamp.VaultListOptions{}
	if all {
		opts.Limit = -1 // SDK treats -1 as "fetch all"
	} else if limit > 0 {
		opts.Limit = limit
	}
	if page > 0 {
		opts.Page = page
	}

	// Get folders using SDK
	foldersResult, err := app.Account().Vaults().List(cmd.Context(), vaultIDNum, opts)
	if err != nil {
		return convertSDKError(err)
	}
	folders := foldersResult.Vaults

	return app.OK(folders,
		output.WithSummary(fmt.Sprintf("%d folders", len(folders))),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "create",
				Cmd:         fmt.Sprintf("basecamp files folder create <name> --in %s", resolvedProjectID),
				Description: "Create folder",
			},
			output.Breadcrumb{
				Action:      "list",
				Cmd:         fmt.Sprintf("basecamp files list --vault <id> --in %s", resolvedProjectID),
				Description: "List folder contents",
			},
		),
	)
}

func newFoldersCreateCmd(project, vaultID *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create a new folder",
		RunE: func(cmd *cobra.Command, args []string) error {
			// Show help when invoked with no arguments
			if len(args) == 0 {
				return missingArg(cmd, "<name>")
			}

			name := args[0]

			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// Resolve project, with interactive fallback
			projectID := *project
			if projectID == "" {
				projectID = app.Flags.Project
			}
			if projectID == "" {
				projectID = app.Config.ProjectID
			}
			if projectID == "" {
				if err := ensureProject(cmd, app); err != nil {
					return err
				}
				projectID = app.Config.ProjectID
			}

			resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
			if err != nil {
				return err
			}

			// Get vault ID
			resolvedVaultID := *vaultID
			if resolvedVaultID == "" {
				resolvedVaultID, err = getVaultID(cmd, app, &resolvedProjectID)
				if err != nil {
					return err
				}
			}

			vaultIDNum, err := strconv.ParseInt(resolvedVaultID, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid folder ID")
			}

			// Create folder using SDK
			req := &basecamp.CreateVaultRequest{
				Title: name,
			}

			folder, err := app.Account().Vaults().Create(cmd.Context(), vaultIDNum, req)
			if err != nil {
				return convertSDKError(err)
			}

			return app.OK(folder,
				output.WithSummary(fmt.Sprintf("Created folder #%d: %s", folder.ID, name)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "list",
						Cmd:         fmt.Sprintf("basecamp files list --vault %d --in %s", folder.ID, resolvedProjectID),
						Description: "List folder contents",
					},
				),
			)
		},
	}

	return cmd
}

func newUploadsCmd(project, vaultID *string) *cobra.Command {
	var limit int
	var page int
	var all bool

	cmd := &cobra.Command{
		Use:     "uploads",
		Aliases: []string{"upload"},
		Short:   "Manage uploaded files",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runUploadsList(cmd, *project, *vaultID, limit, page, all)
		},
	}

	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "Maximum number of files to fetch (0 = all)")
	cmd.Flags().BoolVar(&all, "all", false, "Fetch all files (no limit)")
	cmd.Flags().IntVar(&page, "page", 0, "Fetch a single page (use --all for everything)")

	cmd.AddCommand(
		newUploadsListCmd(project, vaultID),
		newUploadsCreateCmd(project, vaultID),
	)
	rejectUnknownFilesSubcommand(cmd)

	return cmd
}

func newUploadsListCmd(project, vaultID *string) *cobra.Command {
	var limit int
	var page int
	var all bool

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List uploaded files in a folder",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runUploadsList(cmd, *project, *vaultID, limit, page, all)
		},
	}

	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "Maximum number of files to fetch (0 = all)")
	cmd.Flags().BoolVar(&all, "all", false, "Fetch all files (no limit)")
	cmd.Flags().IntVar(&page, "page", 0, "Fetch a single page (use --all for everything)")

	return cmd
}

func runUploadsList(cmd *cobra.Command, project, vaultID string, limit, page int, all bool) error {
	app := appctx.FromContext(cmd.Context())

	// Validate flag combinations
	if all && limit > 0 {
		return output.ErrUsage("--all and --limit are mutually exclusive")
	}
	if page > 0 && (all || limit > 0) {
		return output.ErrUsage("--page cannot be combined with --all or --limit")
	}
	if page > 1 {
		return output.ErrUsage("only --page 1 is supported; use --all to fetch everything")
	}

	if err := ensureAccount(cmd, app); err != nil {
		return err
	}

	// Resolve project, with interactive fallback
	projectID := project
	if projectID == "" {
		projectID = app.Flags.Project
	}
	if projectID == "" {
		projectID = app.Config.ProjectID
	}
	if projectID == "" {
		if err := ensureProject(cmd, app); err != nil {
			return err
		}
		projectID = app.Config.ProjectID
	}

	resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
	if err != nil {
		return err
	}

	// Get vault ID
	resolvedVaultID := vaultID
	if resolvedVaultID == "" {
		resolvedVaultID, err = getVaultID(cmd, app, &resolvedProjectID)
		if err != nil {
			return err
		}
	}

	vaultIDNum, err := strconv.ParseInt(resolvedVaultID, 10, 64)
	if err != nil {
		return output.ErrUsage("Invalid folder ID")
	}

	// Build pagination options
	opts := &basecamp.UploadListOptions{}
	if all {
		opts.Limit = -1 // SDK treats -1 as "fetch all"
	} else if limit > 0 {
		opts.Limit = limit
	}
	if page > 0 {
		opts.Page = page
	}

	// Get uploads using SDK
	uploadsResult, err := app.Account().Uploads().List(cmd.Context(), vaultIDNum, opts)
	if err != nil {
		return convertSDKError(err)
	}
	uploads := uploadsResult.Uploads

	return app.OK(uploads,
		output.WithSummary(fmt.Sprintf("%d files", len(uploads))),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "show",
				Cmd:         fmt.Sprintf("basecamp files show <id> --in %s", resolvedProjectID),
				Description: "Show file details",
			},
		),
	)
}

func newUploadsCreateCmd(project, vaultID *string) *cobra.Command {
	var description string
	var visibleToClients bool
	var notify uploadNotifyFlags

	cmd := &cobra.Command{
		Use:   "create <file>",
		Short: "Upload a file to Docs & Files",
		Long: `Upload a file to a project's Docs & Files area.

Two-step process: the file is first uploaded as an attachment, then created
as an upload in the target folder (vault).`,
		Example: `  basecamp uploads create ./report.pdf --in my-project
  basecamp uploads create ./photo.png --folder 123 --description "Site photo"`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			filePath, err := validateUploadPath(args[0])
			if err != nil {
				return err
			}
			if err := requireNumericID(*vaultID, "folder ID"); err != nil {
				return err
			}
			if err := notify.validate(cmd); err != nil {
				return err
			}
			description, err = resolveContentValue(cmd, description, -1, "--description")
			if err != nil {
				return err
			}
			return runUploadFile(cmd, *project, *vaultID, filePath, description, visibleToClients, notify)
		},
	}

	cmd.Flags().StringVar(&description, "description", "", "Upload description (Markdown); use - to read from stdin")
	notify.register(cmd)
	cmd.Flags().BoolVar(&visibleToClients, "visible-to-clients", false, "Make the upload visible to clients (root Docs & Files folder only; a nested folder inherits its folder's visibility). Omit for the server default.")

	allowDash(cmd, "flag:description")

	addRichTextFormatFlag(cmd)
	return cmd
}

// NewUploadCmd creates the top-level 'upload' shortcut command.
func NewUploadCmd() *cobra.Command {
	var project string
	var vaultID string
	var description string
	var visibleToClients bool
	var notify uploadNotifyFlags

	cmd := &cobra.Command{
		Use:   "upload <file>",
		Short: "Upload a file to Docs & Files",
		Long: `Upload a file to a project's Docs & Files area.

Shortcut for 'basecamp uploads create'. The file is uploaded as an
attachment and then created as an upload in the target folder.

Nobody is notified unless you say who with --notify or --subscribe.`,
		Example: `  basecamp upload ./report.pdf --in my-project
  basecamp upload ./photo.png --folder 123 --description "Site photo"`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			filePath, err := validateUploadPath(args[0])
			if err != nil {
				return err
			}
			if err := requireNumericID(vaultID, "folder ID"); err != nil {
				return err
			}
			if err := notify.validate(cmd); err != nil {
				return err
			}
			description, err = resolveContentValue(cmd, description, -1, "--description")
			if err != nil {
				return err
			}
			return runUploadFile(cmd, project, vaultID, filePath, description, visibleToClients, notify)
		},
	}

	cmd.Flags().StringVarP(&project, "project", "p", "", "Project ID or name")
	cmd.Flags().StringVar(&project, "in", "", "Project ID (alias for --project)")
	cmd.Flags().StringVar(&vaultID, "vault", "", "Folder ID (default: root)")
	cmd.Flags().StringVar(&vaultID, "folder", "", "Folder ID (alias for --vault)")
	cmd.Flags().StringVar(&description, "description", "", "Upload description (Markdown); use - to read from stdin")
	notify.register(cmd)
	cmd.Flags().BoolVar(&visibleToClients, "visible-to-clients", false, "Make the upload visible to clients (root Docs & Files folder only; a nested folder inherits its folder's visibility). Omit for the server default.")

	allowDash(cmd, "flag:description")

	addRichTextFormatFlag(cmd)
	return cmd
}

// resolveVaultClientVisibility returns the *bool to assign to a create request's
// VisibleToClients field. It is nil when --visible-to-clients was not passed
// (server default preserved). When passed, create-time client visibility is only
// honored in the docked/root vault; for a nested folder (Vault.Parent != nil) it
// returns a usage error, because the server would silently inherit folder
// visibility and the visibility endpoint 403s for nested docs/uploads afterward.
// Must be called before any mutating request so a rejection stages nothing.
// vaultFlag is the raw --vault/--folder string ("" = default root, no fetch needed).
func resolveVaultClientVisibility(cmd *cobra.Command, app *appctx.App, vaultFlag string, vaultIDNum int64, value bool) (*bool, error) {
	if !cmd.Flags().Changed("visible-to-clients") {
		return nil, nil
	}
	if vaultFlag != "" { // explicit folder targeted — confirm it's the root vault
		v, err := app.Account().Vaults().Get(cmd.Context(), vaultIDNum)
		if err != nil {
			return nil, convertSDKError(err)
		}
		if v.Parent != nil {
			return nil, output.ErrUsageHint(
				"--visible-to-clients is only supported when creating in the root Docs & Files folder",
				"A nested folder inherits its visibility, which can't be changed per-item afterward. Create in the root folder (omit --vault/--folder), or change the eligible top-level ancestor that controls this folder's visibility before creating.",
			)
		}
	}
	return &value, nil
}

// validateUploadPath normalizes a drag/paste path and checks the file is
// readable. It needs no account and no network, so the upload commands run it
// before resolving a "-" description: a missing file should not cost the caller
// a drained pipe, and a blank pipe must not answer "stdin is empty" instead of
// naming the unreadable file.
func validateUploadPath(filePath string) (string, error) {
	filePath = richtext.NormalizeDragPath(filePath)
	if err := richtext.ValidateFile(filePath); err != nil {
		return "", fmt.Errorf("%s: %w", filePath, err)
	}
	return filePath, nil
}

// uploadNotifyFlags choose who hears about a new file. Without them Basecamp
// tells nobody, unlike a new message or document.
type uploadNotifyFlags struct {
	notify      string
	subscribe   string
	noSubscribe bool
}

func (f *uploadNotifyFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.notify, "notify", "", "Notify and subscribe a group: default (people subscribed to project notifications) or everyone (everyone on the project; clients only when they can see the file)")
	cmd.Flags().StringVar(&f.subscribe, "subscribe", "", "Notify and subscribe specific people (comma-separated names, emails, IDs, or \"me\")")
	cmd.Flags().BoolVar(&f.noSubscribe, "no-subscribe", false, "Notify nobody and subscribe only yourself (the default)")
}

func (f *uploadNotifyFlags) validate(cmd *cobra.Command) error {
	if err := rejectSubscribeConflict(cmd.Flags().Changed("subscribe"), f.noSubscribe, f.subscribe); err != nil {
		return err
	}
	if !cmd.Flags().Changed("notify") {
		return nil
	}
	if f.notify != "default" && f.notify != "everyone" {
		return output.ErrUsageHint(fmt.Sprintf("--notify must be default or everyone, not %q", f.notify), "To notify specific people, use --subscribe <people>")
	}
	if cmd.Flags().Changed("subscribe") || f.noSubscribe {
		return output.ErrUsage("--notify cannot be combined with --subscribe or --no-subscribe")
	}
	return nil
}

func runUploadFile(cmd *cobra.Command, project, vaultID, filePath, description string, visibleToClients bool, notify uploadNotifyFlags) error {
	app := appctx.FromContext(cmd.Context())

	if err := ensureAccount(cmd, app); err != nil {
		return err
	}

	// Normalize drag/paste paths and validate. Callers that read stdin run
	// this first (see validateUploadPath); repeating it is idempotent and
	// keeps this function correct on its own.
	filePath, err := validateUploadPath(filePath)
	if err != nil {
		return err
	}

	// Resolve project, with interactive fallback
	projectID := project
	if projectID == "" {
		projectID = app.Flags.Project
	}
	if projectID == "" {
		projectID = app.Config.ProjectID
	}
	if projectID == "" {
		if err := ensureProject(cmd, app); err != nil {
			return err
		}
		projectID = app.Config.ProjectID
	}

	resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
	if err != nil {
		return err
	}

	// Get vault ID
	resolvedVaultID := vaultID
	if resolvedVaultID == "" {
		resolvedVaultID, err = getVaultID(cmd, app, &resolvedProjectID)
		if err != nil {
			return err
		}
	}

	vaultIDNum, err := strconv.ParseInt(resolvedVaultID, 10, 64)
	if err != nil {
		return output.ErrUsage("Invalid folder ID")
	}

	// Resolve client visibility before any mutating request: a nested-folder
	// target with --visible-to-clients is rejected here so nothing is staged.
	vis, err := resolveVaultClientVisibility(cmd, app, vaultID, vaultIDNum, visibleToClients)
	if err != nil {
		return err
	}

	subscriptions, err := applySubscribeFlags(cmd.Context(), app.Names, notify.subscribe, cmd.Flags().Changed("subscribe"), notify.noSubscribe)
	if err != nil {
		return err
	}

	// Step 1: Upload attachment
	contentType := richtext.DetectMIME(filePath)
	filename := filepath.Base(filePath)

	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("%s: %w", filePath, err)
	}
	defer f.Close()

	// A description that can't be sent is refused before the file is staged.
	descHTML := ""
	if description != "" {
		descHTML, err = richTextToHTML(cmd, description)
		if err != nil {
			return err
		}
	}

	resp, err := app.Account().Attachments().Create(cmd.Context(), filename, contentType, f)
	if err != nil {
		return convertSDKError(err)
	}

	// Step 2: Create upload in vault
	req := &basecamp.CreateUploadRequest{
		AttachableSGID:   resp.AttachableSGID,
		BaseName:         strings.TrimSuffix(filename, filepath.Ext(filename)),
		VisibleToClients: vis,
		Subscriptions:    subscriptions,
	}
	if notify.notify != "" {
		req.Notify = &notify.notify
	}
	if description != "" {
		descHTML, resolveErr := resolveLocalImages(cmd, app, descHTML)
		if resolveErr != nil {
			return resolveErr
		}
		req.Description = descHTML
	}

	upload, err := app.Account().Uploads().Create(cmd.Context(), vaultIDNum, req)
	if err != nil {
		return convertSDKError(err)
	}

	// Derive breadcrumb prefix from the command path so it matches the
	// invocation (e.g. "basecamp files uploads" vs "basecamp uploads").
	uploadsPath := cmd.Parent().CommandPath()
	if cmd.Parent().Parent() == nil {
		// Shortcut command (e.g. "basecamp upload") sits directly under root;
		// point breadcrumbs at the canonical uploads command group.
		uploadsPath = "basecamp uploads"
	}

	return app.OK(upload,
		output.WithSummary(fmt.Sprintf("Uploaded %s (#%d)", filename, upload.ID)),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "show",
				Cmd:         fmt.Sprintf("%s show %d --in %s", uploadsPath, upload.ID, resolvedProjectID),
				Description: "View upload",
			},
			output.Breadcrumb{
				Action:      "list",
				Cmd:         fmt.Sprintf("%s --in %s", uploadsPath, resolvedProjectID),
				Description: "List uploads",
			},
		),
	)
}

func newDocsCmd(project, vaultID *string) *cobra.Command {
	var limit int
	var page int
	var all bool

	cmd := &cobra.Command{
		Use:     "documents",
		Aliases: []string{"document", "doc"},
		Short:   "Manage documents",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDocsList(cmd, *project, *vaultID, limit, page, all)
		},
	}

	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "Maximum number of documents to fetch (0 = all)")
	cmd.Flags().BoolVar(&all, "all", false, "Fetch all documents (no limit)")
	cmd.Flags().IntVar(&page, "page", 0, "Fetch a single page (use --all for everything)")

	cmd.AddCommand(
		newDocsListCmd(project, vaultID),
		newDocsShowCmd(),
		newDocsCreateCmd(project, vaultID),
		newDocsUpdateCmd(project),
	)
	rejectUnknownFilesSubcommand(cmd)

	return cmd
}

// newDocsShowCmd is files show under the documents group, where people editing
// a document look for it.
func newDocsShowCmd() *cobra.Command {
	cmd := newFilesShowCmd()
	cmd.Short = "Show a document"
	cmd.Long = `Show a document, with its content and content_version.

You can pass either a document ID or a Basecamp URL:
  basecamp files documents show 789 --json
  basecamp files documents show https://3.basecamp.com/0000123/buckets/456/documents/789`
	return cmd
}

// newDocsUpdateCmd is files update held to documents, so an upload's or a
// folder's ID given here by mistake changes nothing.
func newDocsUpdateCmd(project *string) *cobra.Command {
	cmd := newItemUpdateCmd(project, "document")
	cmd.Short = "Update a document's title or content"
	cmd.Long = `Update a document's title or content.

Updating only --title or only --content preserves the untouched field.

You can pass either a document ID or a Basecamp URL:
  basecamp files documents update 789 --title "new title" --content-version 1069479400 --in my-project
  basecamp files documents update 789 --content "new content" --overwrite --in my-project

Use --content - to read the new content from stdin, for a long body or a file:
  basecamp files documents update 789 --content - --content-version 1069479400 --in my-project < body.md

--title and --content need --content-version or --overwrite. --content-version
takes the content_version of the read your new text is built from
(basecamp files documents show 789 --json); use that read's version, not one
from a new read. If the document was edited since, nothing is saved and the
command fails: read it again, rebuild your change on what it says now, and pass
that read's content_version. --overwrite replaces the text whatever it says now.`
	return cmd
}

// rejectUnknownFilesSubcommand makes a group that lists when run bare refuse
// words that name none of its subcommands. Cobra hands those to the group as
// arguments, so "files documents get 789" listed every document and exited 0.
// The error names the command that was meant, here or one level up, where
// files keeps what works on every kind of item.
func rejectUnknownFilesSubcommand(group *cobra.Command) {
	group.Args = func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return nil
		}
		return output.ErrUsageHint(
			fmt.Sprintf("unknown command %q for %q", args[0], cmd.CommandPath()),
			filesSubcommandHint(cmd, args),
		)
	}
	// Flags are parsed before Args is checked, so a flag of the command that
	// was meant would be reported as unknown instead of the word before it.
	// Parsing stops at that flag, so what follows it is unknown here and the
	// suggestion can only say to keep it.
	group.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		args := cmd.Flags().Args()
		if cmd != group || len(args) == 0 {
			return err
		}
		unknown := output.AsError(cmd.Args(cmd, args))
		if strings.HasPrefix(unknown.Hint, "Did you mean: ") {
			unknown.Hint += " (with the flags you gave)"
		}
		return unknown
	})
}

func filesSubcommandHint(group *cobra.Command, args []string) string {
	verb, rest := args[0], args[1:]
	if id, _, err := extractWithProject(verb); err == nil && requireNumericID(id, "item ID") == nil {
		verb, rest = "show", args[:1]
	}

	for _, parent := range []*cobra.Command{group, group.Parent()} {
		for _, sub := range parent.Commands() {
			if sub == group || (sub.Name() != verb && !sub.HasAlias(verb) && !slices.Contains(sub.SuggestFor, verb)) {
				continue
			}
			suggestion := sub.CommandPath()
			for _, arg := range rest {
				suggestion += " " + richtext.ShellQuote(arg)
			}
			return fmt.Sprintf("Did you mean: %s", suggestion)
		}
	}
	return fmt.Sprintf("Run: %s --help", group.CommandPath())
}

// rejectFileReference refuses content that is "@" and the path of a file that
// exists. That is how curl reads a file, but here it would be saved as the text
// itself, in place of the whole document.
func rejectFileReference(content, stdinForm string) error {
	path, ok := strings.CutPrefix(content, "@")
	if !ok {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil //nolint:nilerr // not a file, so it is text such as an @mention
	}
	return output.ErrUsageHint(
		fmt.Sprintf("%q would be saved as text, not as the file's contents", content),
		fmt.Sprintf("To use the file's contents, pass it on stdin: %s < %s", stdinForm, richtext.ShellQuote(path)),
	)
}

func newDocsListCmd(project, vaultID *string) *cobra.Command {
	var limit int
	var page int
	var all bool

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List documents in a folder",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDocsList(cmd, *project, *vaultID, limit, page, all)
		},
	}

	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "Maximum number of documents to fetch (0 = all)")
	cmd.Flags().BoolVar(&all, "all", false, "Fetch all documents (no limit)")
	cmd.Flags().IntVar(&page, "page", 0, "Fetch a single page (use --all for everything)")

	return cmd
}

func runDocsList(cmd *cobra.Command, project, vaultID string, limit, page int, all bool) error {
	app := appctx.FromContext(cmd.Context())

	// Validate flag combinations
	if all && limit > 0 {
		return output.ErrUsage("--all and --limit are mutually exclusive")
	}
	if page > 0 && (all || limit > 0) {
		return output.ErrUsage("--page cannot be combined with --all or --limit")
	}
	if page > 1 {
		return output.ErrUsage("only --page 1 is supported; use --all to fetch everything")
	}

	if err := ensureAccount(cmd, app); err != nil {
		return err
	}

	// Resolve project, with interactive fallback
	projectID := project
	if projectID == "" {
		projectID = app.Flags.Project
	}
	if projectID == "" {
		projectID = app.Config.ProjectID
	}
	if projectID == "" {
		if err := ensureProject(cmd, app); err != nil {
			return err
		}
		projectID = app.Config.ProjectID
	}

	resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
	if err != nil {
		return err
	}

	// Get vault ID
	resolvedVaultID := vaultID
	if resolvedVaultID == "" {
		resolvedVaultID, err = getVaultID(cmd, app, &resolvedProjectID)
		if err != nil {
			return err
		}
	}

	vaultIDNum, err := strconv.ParseInt(resolvedVaultID, 10, 64)
	if err != nil {
		return output.ErrUsage("Invalid folder ID")
	}

	// Build pagination options
	opts := &basecamp.DocumentListOptions{}
	if all {
		opts.Limit = -1 // SDK treats -1 as "fetch all"
	} else if limit > 0 {
		opts.Limit = limit
	}
	if page > 0 {
		opts.Page = page
	}

	// Get documents using SDK
	documentsResult, err := app.Account().Documents().List(cmd.Context(), vaultIDNum, opts)
	if err != nil {
		return convertSDKError(err)
	}
	documents := documentsResult.Documents

	return app.OK(documents,
		output.WithSummary(fmt.Sprintf("%d documents", len(documents))),
		output.WithBreadcrumbs(
			output.Breadcrumb{
				Action:      "create",
				Cmd:         fmt.Sprintf("basecamp files doc create <title> --in %s", resolvedProjectID),
				Description: "Create document",
			},
			output.Breadcrumb{
				Action:      "show",
				Cmd:         fmt.Sprintf("basecamp files show <id> --in %s", resolvedProjectID),
				Description: "Show document",
			},
		),
	)
}

func newDocsCreateCmd(project, vaultID *string) *cobra.Command {
	var draft bool
	var subscribe string
	var noSubscribe bool
	var attachFiles []string
	var visibleToClients bool

	cmd := &cobra.Command{
		Use:   "create <title> [content]",
		Short: "Create a new document",
		Long: `Create a new document in a project's Docs & Files area.

Use - as the content argument to read the document body from stdin:
  basecamp docs documents create "Title" - --in my-project < body.md`,
		// Bounded so a stray third token is a usage error rather than being
		// silently dropped after "-" has already drained stdin.
		Args: cobra.MaximumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			// Show help when invoked with no arguments
			if len(args) == 0 {
				return missingArg(cmd, "<title>")
			}

			title := args[0]

			// Resolve "-" before any account or network work, so a bad stdin
			// gets the stdin error rather than "--account is required".
			if err := rejectSubscribeConflict(cmd.Flags().Changed("subscribe"), noSubscribe, subscribe); err != nil {
				return err
			}
			if err := requireNumericID(*vaultID, "folder ID"); err != nil {
				return err
			}

			// Attachment paths are readable or not regardless of the body, so
			// check them before the pipe is drained.
			if err := validateAttachPaths(attachFiles); err != nil {
				return err
			}

			content := ""
			if len(args) > 1 {
				if err := rejectFileReference(args[1], "-"); err != nil {
					return err
				}
				var contentErr error
				content, contentErr = resolveContentValue(cmd, args[1], 1, "[content]")
				if contentErr != nil {
					return contentErr
				}
			}

			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// Resolve subscription flags before project (fail fast on bad input)
			subs, err := applySubscribeFlags(cmd.Context(), app.Names, subscribe, cmd.Flags().Changed("subscribe"), noSubscribe)
			if err != nil {
				return err
			}

			// Resolve project, with interactive fallback
			projectID := *project
			if projectID == "" {
				projectID = app.Flags.Project
			}
			if projectID == "" {
				projectID = app.Config.ProjectID
			}
			if projectID == "" {
				if err := ensureProject(cmd, app); err != nil {
					return err
				}
				projectID = app.Config.ProjectID
			}

			resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
			if err != nil {
				return err
			}

			// Get vault ID
			resolvedVaultID := *vaultID
			if resolvedVaultID == "" {
				resolvedVaultID, err = getVaultID(cmd, app, &resolvedProjectID)
				if err != nil {
					return err
				}
			}

			vaultIDNum, err := strconv.ParseInt(resolvedVaultID, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid folder ID")
			}

			// Resolve client visibility before any mutating request: a nested-folder
			// target with --visible-to-clients is rejected here so nothing is staged.
			vis, err := resolveVaultClientVisibility(cmd, app, *vaultID, vaultIDNum, visibleToClients)
			if err != nil {
				return err
			}

			// Create document using SDK
			// Convert Markdown content to HTML
			html, err := richTextToHTML(cmd, content)
			if err != nil {
				return err
			}

			// Resolve inline images
			html, imgErr := resolveLocalImages(cmd, app, html)
			if imgErr != nil {
				return imgErr
			}

			// Upload explicit --attach files and embed
			if len(attachFiles) > 0 {
				refs, attachErr := uploadAttachments(cmd, app, attachFiles)
				if attachErr != nil {
					return attachErr
				}
				html = richtext.EmbedAttachments(html, refs)
			}

			req := &basecamp.CreateDocumentRequest{
				Title:            title,
				Content:          html,
				Subscriptions:    subs,
				VisibleToClients: vis,
			}
			if draft {
				req.Status = "drafted"
			} else {
				req.Status = "active"
			}

			doc, err := app.Account().Documents().Create(cmd.Context(), vaultIDNum, req)
			if err != nil {
				return convertSDKError(err)
			}

			return app.OK(doc,
				output.WithSummary(fmt.Sprintf("Created document #%d: %s", doc.ID, title)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "show",
						Cmd:         fmt.Sprintf("basecamp files show %d --in %s", doc.ID, resolvedProjectID),
						Description: "View document",
					},
					output.Breadcrumb{
						Action:      "update",
						Cmd:         documentUpdateCmd(doc, resolvedProjectID),
						Description: "Update document",
					},
				),
			)
		},
	}

	cmd.Flags().BoolVar(&draft, "draft", false, "Create as draft (default: published)")
	cmd.Flags().StringVar(&subscribe, "subscribe", "", "Subscribe specific people (comma-separated names, emails, IDs, or \"me\")")
	cmd.Flags().BoolVar(&noSubscribe, "no-subscribe", false, "Don't subscribe anyone else (silent, no notifications)")
	cmd.Flags().StringArrayVar(&attachFiles, "attach", nil, "Attach file (repeatable)")
	cmd.Flags().BoolVar(&visibleToClients, "visible-to-clients", false, "Make the document visible to clients (root Docs & Files folder only; a nested folder inherits its folder's visibility). Omit for the server default.")

	allowDash(cmd, "arg:1")

	addRichTextFormatFlag(cmd)
	return cmd
}

func newFilesShowCmd() *cobra.Command {
	var itemType string
	var dlDir *string
	var cf *commentFlags

	cmd := &cobra.Command{
		Use:        "show <id|url>",
		SuggestFor: []string{"get", "read", "view"},
		Short:      "Show item details",
		Long: `Show details for a folder (vault), document, upload, cloud file or Google
document.

You can pass either an item ID or a Basecamp URL:
  basecamp files show 789
  basecamp files show https://3.basecamp.com/0000123/buckets/456/documents/789`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// The item is read by its account-wide ID, so no project is needed.
			itemIDStr, _, err := extractWithProject(args[0])
			if err != nil {
				return err
			}

			itemID, err := strconv.ParseInt(itemIDStr, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid item ID")
			}

			// Try to detect type if not specified
			var result any
			var bucket *basecamp.Bucket
			var detectedType string
			var title string

			if itemType == "" {
				// Each kind's read of a moved item's old id is redirected to
				// the item, so the kind is taken from what comes back.
				record, src, err := getFileItem(cmd.Context(), app, itemID)
				if err != nil {
					if sdkErr := basecamp.AsError(err); sdkErr == nil || sdkErr.Code != basecamp.CodeNotFound {
						return convertSDKError(err)
					}
				} else {
					result, bucket, title = record, src.bucket, src.title
					detectedType = cmp.Or(fileShowTypes[src.typ], "item")
				}
			} else {
				switch itemType {
				case "vault", "folder":
					vault, err := app.Account().Vaults().Get(cmd.Context(), itemID)
					if err != nil {
						return convertSDKError(err)
					}
					result, bucket = vault, vault.Bucket
					detectedType = "vault"
					title = vault.Title
				case "upload", "file":
					upload, err := app.Account().Uploads().Get(cmd.Context(), itemID)
					if err != nil {
						return convertSDKError(err)
					}
					result, bucket = upload, upload.Bucket
					detectedType = "upload"
					title = upload.Filename
					if title == "" {
						title = upload.Title
					}
				case "document", "doc":
					doc, err := app.Account().Documents().Get(cmd.Context(), itemID)
					if err != nil {
						return convertSDKError(err)
					}
					result, bucket = doc, doc.Bucket
					detectedType = "document"
					title = doc.Title
				case "cloud_file", "cloud":
					cloud, err := app.Account().CloudFiles().Get(cmd.Context(), itemID)
					if err != nil {
						return convertSDKError(err)
					}
					result, bucket = cloud, cloud.Bucket
					detectedType = "cloud_file"
					title = cloud.Title
				case "google_document", "google_doc", "gdoc":
					google, err := app.Account().GoogleDocuments().Get(cmd.Context(), itemID)
					if err != nil {
						return convertSDKError(err)
					}
					result, bucket = google, google.Bucket
					detectedType = "google_document"
					title = google.Title
				default:
					return output.ErrUsageHint(
						fmt.Sprintf("Invalid type: %s", itemType),
						"Use: vault, upload, document, cloud_file, or google_document",
					)
				}
			}

			if result == nil {
				return output.ErrNotFound("item", itemIDStr)
			}
			// A moved item's old id redirects to the item at its new id, and
			// only the new id takes writes.
			switch item := result.(type) {
			case *basecamp.Vault:
				itemIDStr = strconv.FormatInt(item.ID, 10)
			case *basecamp.Upload:
				itemIDStr = strconv.FormatInt(item.ID, 10)
			case *basecamp.Document:
				itemIDStr = strconv.FormatInt(item.ID, 10)
			case *basecamp.CloudFile:
				itemIDStr = strconv.FormatInt(item.ID, 10)
			case *basecamp.GoogleDocument:
				itemIDStr = strconv.FormatInt(item.ID, 10)
			}

			summary := fmt.Sprintf("%s: %s", detectedType, title)

			var breadcrumbs []output.Breadcrumb
			if detectedType != "cloud_file" && detectedType != "google_document" {
				updateCmd := fmt.Sprintf("basecamp files update %s --in %s", itemIDStr, recordProject(bucket))
				if doc, ok := result.(*basecamp.Document); ok {
					updateCmd = documentUpdateCmd(doc, recordProject(bucket))
				}
				breadcrumbs = append(breadcrumbs, output.Breadcrumb{
					Action:      "update",
					Cmd:         updateCmd,
					Description: "Update item",
				})
			}

			if detectedType == "vault" {
				breadcrumbs = append(breadcrumbs, output.Breadcrumb{
					Action:      "contents",
					Cmd:         fmt.Sprintf("basecamp files list --vault %s --in %s", itemIDStr, recordProject(bucket)),
					Description: "List contents",
				})
			}

			enrichment := fetchCommentsForRecording(cmd.Context(), app, itemIDStr, cf)

			opts := []output.ResponseOption{
				output.WithSummary(summary),
				output.WithBreadcrumbs(breadcrumbs...),
			}

			data := result
			attachmentNotice := ""
			if detectedType == "document" {
				doc, ok := result.(*basecamp.Document)
				if ok {
					attachments := downloadableAttachments(richtext.ParseAttachments(doc.Content))
					if len(attachments) > 0 {
						dl := runDownloadAttachments(cmd, app, attachments, dlDir)
						var dlResults []attachmentResult
						if dl != nil {
							dlResults = dl.Results
						}
						data = withAttachmentMeta(doc, "content", attachments, dlResults)
						attachmentNotice = fmt.Sprintf("%d attachment(s) — download: basecamp attachments download %s",
							len(attachments), itemIDStr)
						if dl != nil && dl.Notice != "" {
							attachmentNotice += "; " + dl.Notice
						}
						opts = append(opts,
							output.WithBreadcrumbs(attachmentBreadcrumb(itemIDStr, len(attachments))),
						)
					}
				}
			}

			data, extraOpts := enrichment.apply(data, attachmentNotice)
			opts = append(opts, extraOpts...)

			return app.OK(data, opts...)
		},
	}

	cmd.Flags().StringVarP(&itemType, "type", "t", "", "Item type (vault, upload, document, cloud_file, google_document)")
	dlDir = addDownloadAttachmentsFlag(cmd)
	cf = addCommentFlags(cmd, false)

	return cmd
}

func newFilesVersionsCmd(project *string) *cobra.Command {
	var limit int
	var page int
	var all bool

	cmd := &cobra.Command{
		Use:   "versions <upload_id|url>",
		Short: "List an upload's versions",
		Long: `List every version of an uploaded file.

Replacing a file in Basecamp keeps the earlier copies as versions of the same
upload, so the upload ID stays stable while its contents change.

You can pass either an upload ID or a Basecamp URL:
  basecamp files versions 789 --in my-project
  basecamp files versions https://3.basecamp.com/0000123/buckets/456/uploads/789`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			// Validate flag combinations
			if all && limit > 0 {
				return output.ErrUsage("--all and --limit are mutually exclusive")
			}
			if page > 0 && (all || limit > 0) {
				return output.ErrUsage("--page cannot be combined with --all or --limit")
			}
			if page > 1 {
				return output.ErrUsage("only --page 1 is supported; use --all to fetch everything")
			}

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			uploadIDStr, err := extractID(args[0])
			if err != nil {
				return err
			}
			uploadID, err := strconv.ParseInt(uploadIDStr, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid upload ID")
			}

			// Build pagination options. The SDK treats Limit 0 as "every
			// version", which is also this command's default.
			opts := &basecamp.UploadVersionListOptions{}
			if limit > 0 {
				opts.Limit = limit
			}
			if page > 0 {
				opts.Page = page
			}

			versionsResult, err := app.Account().Uploads().ListVersions(cmd.Context(), uploadID, opts)
			if err != nil {
				return convertSDKError(err)
			}
			versions := flattenUploadVersions(versionsResult.Versions)

			// Breadcrumbs reuse the caller's own reference: a pasted URL keeps
			// its project scope, and an explicit --project carries over —
			// unlike versions, both follow-up commands resolve a project
			// before fetching, so a bare ID could prompt or fail headless.
			ref := richtext.ShellQuote(args[0])
			scope := breadcrumbScope(scopeProject(app, *project))

			respOpts := []output.ResponseOption{
				output.WithSummary(fmt.Sprintf("%d versions of upload #%s", len(versions), uploadIDStr)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "show",
						Cmd:         fmt.Sprintf("basecamp files show %s%s", ref, scope),
						Description: "Show file details",
					},
					output.Breadcrumb{
						Action:      "download",
						Cmd:         fmt.Sprintf("basecamp files download %s%s", ref, scope),
						Description: "Download the current version",
					},
				),
			}

			if notice := output.TruncationNoticeWithTotal(len(versions), versionsResult.Meta.TotalCount); notice != "" {
				respOpts = append(respOpts, output.WithNotice(notice))
			}

			return app.OK(versions, respOpts...)
		},
	}

	cmd.Flags().IntVarP(&limit, "limit", "n", 0, "Maximum number of versions to fetch (0 = all)")
	cmd.Flags().BoolVar(&all, "all", false, "Fetch all versions (no limit)")
	cmd.Flags().IntVar(&page, "page", 0, "Fetch a single page (use --all for everything)")

	return cmd
}

// flattenUploadVersions turns version events into display rows. Each element is
// an event — "created"/"active" records the original file, "blob_changed" a
// replacement — with the file it recorded nested under upload. The row id is
// the EVENT's id: it is not an upload id and no files command accepts it, which
// is why the breadcrumbs above address the upload by the id the user gave.
// A version whose recordable no longer resolves carries no upload at all, so
// the file columns stay empty rather than inventing zero values.
func flattenUploadVersions(versions []basecamp.UploadVersion) []map[string]any {
	rows := make([]map[string]any, 0, len(versions))
	for _, v := range versions {
		row := map[string]any{
			"id":      v.ID,
			"action":  v.Action,
			"created": v.CreatedAt,
			"creator": v.Creator.Name,
		}
		if v.Upload != nil {
			row["filename"] = v.Upload.Filename
			if v.Upload.ByteSize != nil {
				row["byte_size"] = *v.Upload.ByteSize
			}
			row["current"] = v.Upload.Current
			row["download_url"] = v.Upload.DownloadURL
		}
		rows = append(rows, row)
	}
	return rows
}

func newFilesReplaceCmd(project *string) *cobra.Command {
	var description string
	var baseName string

	cmd := &cobra.Command{
		Use:     "replace <upload-id|url> <file>",
		Aliases: []string{"new-version"},
		Short:   "Replace an upload's file with a new version",
		Long: `Replace an uploaded file with a new version.

The upload keeps its ID, URL and comments; the previous file becomes a past
version (see 'basecamp files versions'). Use this instead of a fresh upload
when publishing a new build of the same file, so its published link keeps
working.

Nobody is notified, and the description carries forward unless --description
is given.

You can pass either an upload ID or a Basecamp URL:
  basecamp files replace 789 ./build-v2.exe
  basecamp files replace https://3.basecamp.com/0000123/buckets/456/uploads/789 ./build-v2.exe`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			uploadIDStr, err := extractID(args[0])
			if err != nil {
				return err
			}
			uploadID, err := strconv.ParseInt(uploadIDStr, 10, 64)
			if err != nil || uploadID <= 0 {
				return output.ErrUsage("Invalid upload ID")
			}

			filePath := richtext.NormalizeDragPath(args[1])
			if err := richtext.ValidateFile(filePath); err != nil {
				return fmt.Errorf("%s: %w", filePath, err)
			}

			// A URL-shaped argument must live on a trusted Basecamp host: the
			// URL router is host-agnostic, so a look-alike on an
			// attacker-controlled host would otherwise pass the identity checks
			// and retarget the configured account's upload — the confused-deputy
			// case hostutil exists to prevent. That, and whether the URL names a
			// single upload at all, need only the configured base URL, so they
			// run before the read; only the account comparison waits.
			var parsedURL *urlarg.Parsed
			if urlarg.IsURL(args[0]) {
				if !hostutil.IsTrustedBasecampHost(args[0], app.Config.BaseURL) {
					return output.ErrUsage("refusing untrusted host in URL — expected a Basecamp URL")
				}
				parsedURL = urlarg.Parse(args[0])
			}
			if parsedURL != nil {
				if parsedURL.Type != "uploads" {
					return output.ErrUsage(fmt.Sprintf("URL identifies a %s recording, not an upload", parsedURL.Type))
				}
				// A collection URL (/vaults/456/uploads, /buckets/456/uploads)
				// also parses as type "uploads", but its extracted ID is the
				// PARENT's — the identity predicate needs the recording half
				// too, or extractID retargets a same-numbered upload.
				if parsedURL.RecordingID == "" {
					return output.ErrUsage("URL identifies an uploads listing, not a single upload")
				}
			}

			// Syntactic checks first, then "-", then account and network: a
			// malformed ID, missing file or foreign host is answered without
			// waiting on the producer. The account-identity checks below need
			// the session account, so they necessarily follow. Only an exact
			// "-" reads stdin; --description "" stays the clear idiom.
			description, err := resolveContentValue(cmd, description, -1, "--description")
			if err != nil {
				return err
			}

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// A pasted URL names its own account; refuse one that isn't the
			// session's before anything is staged — extractID keeps only the
			// numeric ID, which would silently retarget the configured
			// account's same-numbered upload on a mutating request. Host and
			// shape were settled before the read; only this needed the account.
			if parsedURL != nil && parsedURL.AccountID != "" && !accountIDsEqual(parsedURL.AccountID, app.Config.AccountID) {
				return output.ErrUsage(fmt.Sprintf("URL is for account %s, but this session uses account %s", parsedURL.AccountID, app.Config.AccountID))
			}

			// Resolve the description first: its local-image references can
			// fail deterministically, and staging a large replacement before
			// finding that out wastes the whole transfer. A nil Description
			// carries the previous version's forward; --description "" clears.
			var descPtr *string
			if cmd.Flags().Changed("description") {
				descHTML := ""
				if description != "" {
					descHTML, err = richTextToHTML(cmd, description)
					if err != nil {
						return err
					}
					if descHTML, err = resolveLocalImages(cmd, app, descHTML); err != nil {
						return err
					}
				}
				descPtr = basecamp.Ptr(descHTML)
			}

			// Step 1: stage the new file as an attachment (same two-step flow
			// as uploads create).
			contentType := richtext.DetectMIME(filePath)
			filename := filepath.Base(filePath)

			f, err := os.Open(filePath)
			if err != nil {
				return fmt.Errorf("%s: %w", filePath, err)
			}
			defer f.Close()

			resp, err := app.Account().Attachments().Create(cmd.Context(), filename, contentType, f)
			if err != nil {
				return convertSDKError(err)
			}

			// Step 2: replace the upload's file.
			req := &basecamp.CreateUploadVersionRequest{
				AttachableSGID: resp.AttachableSGID,
				BaseName:       baseName,
				Description:    descPtr,
			}

			upload, err := app.Account().Uploads().CreateVersion(cmd.Context(), uploadID, req)
			if err != nil {
				return convertSDKError(err)
			}

			// Breadcrumbs reuse the caller's own reference and carry an
			// explicit --project: download resolves a project before fetching,
			// so a bare ID without the scope could prompt or fail headless.
			ref := richtext.ShellQuote(args[0])
			scope := breadcrumbScope(scopeProject(app, *project))

			return app.OK(upload,
				output.WithSummary(fmt.Sprintf("Replaced upload #%d's file with %s", upload.ID, upload.Filename)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "versions",
						Cmd:         fmt.Sprintf("basecamp files versions %s%s", ref, scope),
						Description: "List versions",
					},
					output.Breadcrumb{
						Action:      "download",
						Cmd:         fmt.Sprintf("basecamp files download %s%s", ref, scope),
						Description: "Download the new version",
					},
				),
			)
		},
	}

	cmd.Flags().StringVar(&description, "description", "", "New description (Markdown); omit to carry the current one forward; use - to read from stdin")
	cmd.Flags().StringVar(&baseName, "base-name", "", "Rename the file (without extension); omit to keep the uploaded file's name")

	allowDash(cmd, "flag:description")

	addRichTextFormatFlag(cmd)
	return cmd
}

// shellQuote is richtext.ShellQuote under the name this package gave its own
// copy, which this change removed. One call site is left — connect_run.go,
// which another change owns — and this goes when that one moves.
func shellQuote(s string) string { return richtext.ShellQuote(s) }

// scopeProject resolves the project value a breadcrumb should carry: the
// group-level flag, else the root-level --project (app.Flags.Project) — the
// same precedence the fetch paths use, minus the config default, which a
// copier's own config supplies.
func scopeProject(app *appctx.App, project string) string {
	if project != "" {
		return project
	}
	return app.Flags.Project
}

// breadcrumbScope renders the --project suffix for a breadcrumb command.
func breadcrumbScope(project string) string {
	if project == "" {
		return ""
	}
	return " --project " + richtext.ShellQuote(project)
}

func newFilesUpdateCmd(project *string) *cobra.Command {
	return newItemUpdateCmd(project, "")
}

// newItemUpdateCmd updates an item of the given type. With none, the caller
// can name one with --type, and otherwise it is detected.
func newItemUpdateCmd(project *string, itemType string) *cobra.Command {
	var title string
	var content string
	var contentVersion string
	var overwrite bool

	cmd := &cobra.Command{
		Use:        "update <id|url>",
		SuggestFor: []string{"edit"},
		Short:      "Update a document, vault, or upload",
		Long: `Update a document, vault, or upload.

For documents, updating only --title or only --content preserves the untouched field.

You can pass either an item ID or a Basecamp URL:
  basecamp files update 789 --title "new title" --content-version 1069479400 --in my-project
  basecamp files update 789 --content "new content" --overwrite --in my-project

Use --content - to read the new content from stdin, for a long body or a file:
  basecamp files update 789 --content - --content-version 1069479400 --in my-project < body.md

A document's --title or --content needs --content-version or --overwrite.
--content-version takes the content_version of the read your new text is built
from (basecamp files show 789 --json); use that read's version, not one from a
new read. If the document was edited since, nothing is saved and the command
fails: read it again, rebuild your change on what it says now, and pass that
read's content_version. --overwrite replaces the text whatever it says now.
Uploads and folders take neither.`,
		Annotations: map[string]string{"agent_notes": "Document updates preserve untouched title/content by fetching current state first because BC3 rebuilds documents from permitted params on PUT; explicit clears via --title \"\"/--content \"\" are sent as an explicit \"\" through a whole-document replace, never by omission, so they hold whether BC3 rebuilds the document or keeps what a body leaves out. Upload/vault updates do not clear by omission, so empty-valued flags are rejected CLI-side. A document title or content change needs --content-version (the content_version of the read the new text is built from, never a fresh read's) or --overwrite; the CLI sends only the caller's version, never one from its own read of the document. Both flags are refused before any write for an upload or folder, which have no content version."},
		Args:        cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// Extract ID and project from URL if provided
			itemIDStr, urlProjectID, err := extractWithProject(args[0])
			if err != nil {
				return err
			}

			itemID, err := strconv.ParseInt(itemIDStr, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid item ID")
			}

			// Syntactic checks first, then "-", then account and network: a
			// malformed ID is answered without waiting on the producer, and a
			// blank pipe cannot mask it. The --type vocabulary is checked here
			// too — the switch below cannot move, since its no-op branches read
			// the resolved content, but an unknown type dooms the invocation on
			// its own and must not cost the caller a drained pipe.
			itemType = strings.ToLower(strings.TrimSpace(itemType))
			switch itemType {
			case "", "document", "doc", "vault", "folder", "upload", "file":
			default:
				return output.ErrUsageHint(
					fmt.Sprintf("Invalid type: %s", itemType),
					"Use: vault, document, or upload",
				)
			}

			// Uploads and folders have no content version. A typed one is refused
			// here; an untyped one is refused once the probes below detect it,
			// still before anything is written.
			var cvErr error
			contentVersion, cvErr = contentVersionFlag(cmd, contentVersion)
			if cvErr != nil {
				return cvErr
			}
			guarded, err := editGuardFlags(cmd)
			if err != nil {
				return err
			}
			if guarded {
				switch itemType {
				case "vault", "folder", "upload", "file":
					return contentVersionNotDocumentError(itemType)
				}
			}
			app := appctx.FromContext(cmd.Context())
			// Read before ensureAccount, so an account given this run is named
			// in the read command a hint suggests (see newFollowUpScope).
			scope := newFollowUpScope(app)

			// A document's new title or content replaces what it says now, which
			// may hold an edit saved after the caller's read. A typed document is
			// held to that here, before stdin or the network; a probed one once
			// the probe finds it, still before any write.
			// Whitespace-only values change nothing (the no-op gate below says
			// so), and "-" is stdin, unread yet, so it counts as text.
			docTextChanged := (cmd.Flags().Changed("title") && (title == "" || strings.TrimSpace(title) != "")) ||
				(cmd.Flags().Changed("content") && (content == "" || content == "-" || strings.TrimSpace(content) != ""))
			switch itemType {
			case "document", "doc":
				if docTextChanged && !guarded {
					hintProject := *project
					if hintProject == "" {
						hintProject = urlProjectID
					}
					if hintProject == "" {
						hintProject = app.Flags.Project
					}
					if hintProject == "" {
						hintProject = app.Config.ProjectID
					}
					if hintProject == "" {
						hintProject = projectPlaceholder
					}
					return editGuardError("document", documentReadCmd(itemIDStr, hintProject, scope.args(app.Config.AccountID)))
				}
			}

			// --content is meaningless for a folder, and whether it was given is
			// knowable before its value is: the switch below needs the resolved
			// content for its no-op branches, this does not.
			if cmd.Flags().Changed("content") {
				switch itemType {
				case "vault", "folder":
					return output.ErrUsage("--content can only be used with --type document or upload")
				}
			}

			if err := rejectFileReference(content, "--content -"); err != nil {
				return err
			}

			// Only an exact "-" reads stdin; --content "" stays the clear idiom.
			var contentErr error
			content, contentErr = resolveContentValue(cmd, content, -1, "--content")
			if contentErr != nil {
				return contentErr
			}

			titleChanged := cmd.Flags().Changed("title")
			contentChanged := cmd.Flags().Changed("content")
			titleTrimmed := strings.TrimSpace(title)
			contentTrimmed := strings.TrimSpace(content)
			// Effective-set booleans drive both the no-op gate and the request
			// builders so whitespace-only values never reach the wire.
			// Documents accept exact "" as an explicit clear; uploads/vaults do not.
			docTitleSet := titleChanged && (title == "" || titleTrimmed != "")
			docContentSet := contentChanged && (content == "" || contentTrimmed != "")
			nonDocTitleSet := titleChanged && titleTrimmed != ""
			nonDocContentSet := contentChanged && contentTrimmed != ""
			switch itemType {
			case "", "document", "doc":
				if !docTitleSet && !docContentSet {
					return noChanges(cmd)
				}
			case "vault", "folder":
				if contentChanged {
					return output.ErrUsage("--content can only be used with --type document or upload")
				}
				if !nonDocTitleSet {
					return noChanges(cmd)
				}
			case "upload", "file":
				if !nonDocTitleSet && !nonDocContentSet {
					return noChanges(cmd)
				}
			default:
				return output.ErrUsageHint(
					fmt.Sprintf("Invalid type: %s", itemType),
					"Use: vault, document, or upload",
				)
			}

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// Resolve project - use URL > flag > config, with interactive fallback
			projectID := *project
			if projectID == "" && urlProjectID != "" {
				projectID = urlProjectID
			}
			if projectID == "" {
				projectID = app.Flags.Project
			}
			if projectID == "" {
				projectID = app.Config.ProjectID
			}
			if projectID == "" {
				if err := ensureProject(cmd, app); err != nil {
					return err
				}
				projectID = app.Config.ProjectID
			}

			resolvedProjectID, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
			if err != nil {
				return err
			}

			// Auto-detect type if not specified
			var result any
			var detectedType string

			if itemType != "" {
				switch itemType {
				case "vault", "folder":
					req := &basecamp.UpdateVaultRequest{Title: title}
					vault, err := app.Account().Vaults().Update(cmd.Context(), itemID, req)
					if err != nil {
						return convertSDKError(err)
					}
					result = vault
					detectedType = "vault"
				case "document", "doc":
					doc, err := updateDocument(cmd, app, itemID, nil, docTitleSet, docContentSet, title, content, contentVersion)
					if err != nil {
						return convertUpdateError(err, "document", documentReadCmd(itemIDStr, resolvedProjectID, scope.args(app.Config.AccountID)))
					}
					result = doc
					detectedType = "document"
				case "upload", "file":
					req := &basecamp.UpdateUploadRequest{}
					if nonDocTitleSet {
						req.BaseName = title
					}
					if nonDocContentSet {
						descHTML, err := richTextToHTML(cmd, content)
						if err != nil {
							return err
						}
						descHTML, err = resolveLocalImages(cmd, app, descHTML)
						if err != nil {
							return err
						}
						req.Description = basecamp.Ptr(descHTML)
					}
					upload, err := app.Account().Uploads().Update(cmd.Context(), itemID, req)
					if err != nil {
						return convertSDKError(err)
					}
					result = upload
					detectedType = "upload"
				default:
					return output.ErrUsageHint(
						fmt.Sprintf("Invalid type: %s", itemType),
						"Use: vault, document, or upload",
					)
				}
			} else {
				// Auto-detect type by trying each in order
				// Track first error to check if it was 404 or something else
				var firstErr error

				// Try document first (most common update case)
				existingDoc, err := app.Account().Documents().Get(cmd.Context(), itemID)
				if err == nil {
					if !guarded {
						return editGuardError("document", documentReadCmd(itemIDStr, resolvedProjectID, scope.args(app.Config.AccountID)))
					}
					// existingDoc carries the surviving field into a Replace; its
					// content_version is never sent in place of the caller's.
					doc, err := updateDocument(cmd, app, itemID, existingDoc, docTitleSet, docContentSet, title, content, contentVersion)
					if err != nil {
						return convertUpdateError(err, "document", documentReadCmd(itemIDStr, resolvedProjectID, scope.args(app.Config.AccountID)))
					}
					result = doc
					detectedType = "document"
				} else {
					firstErr = err
					// Try vault
					_, err = app.Account().Vaults().Get(cmd.Context(), itemID)
					if err == nil {
						if guarded {
							return contentVersionNotDocumentError("vault")
						}
						if contentChanged {
							return output.ErrUsage("detected a folder/vault; use --title to rename it")
						}
						if !nonDocTitleSet {
							return noChanges(cmd)
						}
						req := &basecamp.UpdateVaultRequest{Title: title}
						vault, err := app.Account().Vaults().Update(cmd.Context(), itemID, req)
						if err != nil {
							return convertSDKError(err)
						}
						result = vault
						detectedType = "vault"
					} else {
						// Try upload
						_, err = app.Account().Uploads().Get(cmd.Context(), itemID)
						if err == nil {
							if guarded {
								return contentVersionNotDocumentError("upload")
							}
							if !nonDocTitleSet && !nonDocContentSet {
								return noChanges(cmd)
							}
							req := &basecamp.UpdateUploadRequest{}
							if nonDocTitleSet {
								req.BaseName = title
							}
							if nonDocContentSet {
								descHTML, err := richTextToHTML(cmd, content)
								if err != nil {
									return err
								}
								descHTML, err = resolveLocalImages(cmd, app, descHTML)
								if err != nil {
									return err
								}
								req.Description = basecamp.Ptr(descHTML)
							}
							upload, err := app.Account().Uploads().Update(cmd.Context(), itemID, req)
							if err != nil {
								return convertSDKError(err)
							}
							result = upload
							detectedType = "upload"
						} else {
							// All probes failed - check if first error was 404 or something else
							if sdkErr := basecamp.AsError(firstErr); sdkErr == nil || sdkErr.Code != basecamp.CodeNotFound {
								// Return actual error (auth, permission, network, etc.)
								return convertSDKError(firstErr)
							}
							return output.ErrUsageHint(
								fmt.Sprintf("Item %s not found", itemIDStr),
								"Specify --type if needed",
							)
						}
					}
				}
			}

			return app.OK(result,
				output.WithSummary(fmt.Sprintf("Updated %s #%s", detectedType, itemIDStr)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "show",
						Cmd:         fmt.Sprintf("basecamp files show %s --in %s", itemIDStr, resolvedProjectID),
						Description: "View item",
					},
				),
			)
		},
	}

	cmd.Flags().StringVarP(&title, "title", "t", "", "New title")
	cmd.Flags().StringVarP(&content, "content", "c", "", "New content; use - to read from stdin")
	if itemType == "" {
		cmd.Flags().StringVar(&itemType, "type", "", "Item type (vault, document, upload)")
	}
	cmd.Flags().StringVar(&contentVersion, "content-version", "", "Documents only: the content_version of the read your new title or content is built from; if the document was edited since, nothing is saved")
	cmd.Flags().BoolVar(&overwrite, "overwrite", false, "Documents only: replace the title or content whatever the document says now, instead of --content-version")

	allowDash(cmd, "flag:content")

	addRichTextFormatFlag(cmd)
	return cmd
}

// contentVersionNotDocumentError refuses --content-version and --overwrite for
// an item that has no content version: among files, only documents carry one.
func contentVersionNotDocumentError(itemType string) error {
	noun := "an upload"
	if itemType == "vault" || itemType == "folder" {
		noun = "a folder"
	}
	return output.ErrUsageHint(
		fmt.Sprintf("--content-version and --overwrite apply only to documents, and this is %s", noun),
		"Leave them off to update it",
	)
}

// documentReadCmd is the command that reads a document again, for the hints on
// a content version conflict and a missing guard flag. scopeArgs carries the
// profile and an account given this run (followUpScope.args).
// The project can be a name as given to --in, so it is shell-quoted; the
// <project> placeholder, for when none is known, is left for the reader to fill.
func documentReadCmd(itemIDStr, projectID, scopeArgs string) string {
	if projectID != projectPlaceholder {
		projectID = richtext.ShellQuote(projectID)
	}
	return fmt.Sprintf("basecamp files show %s --in %s --json", itemIDStr, projectID) + scopeArgs
}

const projectPlaceholder = "<project>"

// documentUpdateCmd suggests the edit that builds on doc, the read the caller
// is looking at, so it carries that read's content_version.
func documentUpdateCmd(doc *basecamp.Document, project string) string {
	version := cmp.Or(doc.ContentVersion, "<content_version>")
	return fmt.Sprintf("basecamp files update %d --in %s --content <content> --content-version %s", doc.ID, project, version)
}

func updateDocument(cmd *cobra.Command, app *appctx.App, itemID int64, existingDoc *basecamp.Document, setTitle, setContent bool, title, content, contentVersion string) (*basecamp.Document, error) {
	// setTitle/setContent are caller-computed effective flags: they're true when
	// the user provided either a non-whitespace value or an explicit empty
	// string. Whitespace-only values arrive as setTitle=false/setContent=false
	// so the existing field is preserved.
	//
	// Documents().Update is one PUT of the fields it sets, and Basecamp keeps
	// the rest (bc3#15113), so a single-field update preserves the other field
	// without a fetch. The one instruction it cannot carry is an explicit
	// clear — its empty string means "leave the field alone" — so
	// --title "" / --content "" route to Documents().Replace, with the cleared
	// field sent as an explicit "" and the surviving field carried over
	// verbatim. Never clear by omission: BC3 keeps what a document PUT leaves
	// out once updates are partial (bc3#15113). The wire-shape assertions in
	// TestFilesUpdateDocumentEmptyTitleClearsWhilePreservingContent and
	// TestFilesUpdateDocumentEmptyContentClearsWhilePreservingTitle pin this.
	//
	// contentVersion is the caller's --content-version ("" for none), and both
	// requests send it as given. existingDoc, and the read below, supply only
	// the surviving field: their content_version is never sent, since a version
	// read just to be sent always matches and would overwrite the edit it
	// should have stopped at.
	clearTitle := setTitle && title == ""
	clearContent := setContent && content == ""

	// Clearing both is CLI policy, not a server limit: the SDK and BC3 accept
	// title and content both sent as "", which empties the whole document
	// (it reads back "Untitled" with no body). Refuse it rather than erase a
	// document on one command; clearing one field at a time still works.
	if clearTitle && clearContent {
		return nil, output.ErrUsage("Cannot clear both --title and --content at once; clear one at a time or provide a new value")
	}

	var docHTML string
	if setContent && content != "" {
		var err error
		docHTML, err = richTextToHTML(cmd, content)
		if err != nil {
			return nil, err
		}
		docHTML, err = resolveLocalImages(cmd, app, docHTML)
		if err != nil {
			return nil, err
		}
	}

	if !clearTitle && !clearContent {
		req := &basecamp.UpdateDocumentRequest{ContentVersion: contentVersion}
		if setTitle {
			req.Title = title
		}
		if setContent {
			req.Content = docHTML
		}
		return app.Account().Documents().Update(cmd.Context(), itemID, req)
	}

	if existingDoc == nil {
		var err error
		existingDoc, err = app.Account().Documents().Get(cmd.Context(), itemID)
		if err != nil {
			return nil, err
		}
	}

	req := &basecamp.ReplaceDocumentRequest{Title: basecamp.Ptr(""), Content: basecamp.Ptr(""), ContentVersion: contentVersion}
	if !clearTitle {
		effective := existingDoc.Title
		if setTitle {
			effective = title
		}
		req.Title = basecamp.Ptr(effective)
	}
	if !clearContent {
		effective := existingDoc.Content
		if setContent {
			effective = docHTML
		}
		req.Content = basecamp.Ptr(effective)
	}
	return app.Account().Documents().Replace(cmd.Context(), itemID, req)
}

// refuseMovingAsFile refuses to move anything but a document, file or folder.
// Basecamp would: a to-do goes into another list this way, and clients may see
// it there, without the checks its own commands make. What can't be found is
// left to Basecamp's answer.
func refuseMovingAsFile(ctx context.Context, app *appctx.App, id int64) error {
	item, err := app.Account().Recordings().Get(ctx, id)
	if err != nil {
		if err = convertSDKError(err); output.AsError(err).Code == output.CodeNotFound {
			return nil
		}
		return err
	}
	switch string(item.Type) {
	case "Document", "Upload", "Vault", "CloudFile", "GoogleDocument":
		return nil
	}
	return output.ErrUsageHint(fmt.Sprintf("#%d is a %s, not a document, file or folder", id, item.Type),
		"See how to move it: basecamp move --help")
}

func newFilesMoveCmd() *cobra.Command {
	var to string
	var position int
	var toProject, toFolder string

	cmd := &cobra.Command{
		Use:   "move <id|url>...",
		Short: "Move documents, files or folders to another folder or project",
		Long: `Move a document, upload, or folder into another folder in the same project,
or move items into another project's Docs & Files.

--to moves within the project: the item keeps its ID, comments, and history,
and a folder takes everything inside it along. Moving into the folder an item
is already in changes only its position. You can pass IDs or Basecamp URLs for
both the item and the folder:
  basecamp files move 789 --to 456
  basecamp files move 789 --to 456 --position 1
  basecamp files move https://3.basecamp.com/0000123/buckets/1/documents/789 --to https://3.basecamp.com/0000123/buckets/1/vaults/456

--to-project and --to-folder move documents, uploads, cloud files, Google
documents and folders into another project, as the web's Move… does. Each one
lands under a new ID; several IDs move one by one, as the web's bulk Move… does:
  basecamp files move 789 --to-project "Marketing"
  basecamp files move 789 --to-project "Marketing" --to-folder "Contracts"
  basecamp files move 789 790 --to-folder https://3.basecamp.com/0000123/buckets/999/vaults/555
--to-folder takes a folder ID or URL anywhere, or with --to-project the title of
a folder at the top of that project's Docs & Files. The command waits for
Basecamp to finish and shows each item where it landed.

An item hidden from clients goes into a folder they can see only with
--visible-to-clients.`,
		Example: `  basecamp files move 789 --to 456
  basecamp files move 789 --to-project "Marketing" --to-folder "Contracts"`,
		Annotations: map[string]string{"agent_notes": "--to moves within one project in place: the ID, URL, and comments stay the same; --position is 1-indexed (default: first). " +
			"--to-project/--to-folder move into another project's Docs & Files under a NEW id: output data.id is the new id and data.source_id the old (several IDs: a list). Write to the new id; the old id stops taking changes, and reading it follows the move. " +
			"--to-project alone lands at the top of that project's Docs & Files; --to-folder <id|url> picks any folder, nested ones included, and --to-folder <title> with --to-project a top-level folder. " +
			"--to/--position cannot be combined with --to-project/--to-folder. A --to folder in another project, or a --to-folder in the item's own project, is refused with the command that fits. " +
			"Several IDs move one by one, and naming one item twice (even by its old and new id) is refused before any moves. If any is not moved the command exits non-zero and reports each: run it again only for the ones it says Basecamp refused, never for one it reports moved or not settled. " +
			"An in_progress error names its filing: do not move it again; basecamp filings show <filing id> gives its new id once it lands."},
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if familyFilingSet(cmd, filesFamily()) {
				if to != "" || cmd.Flags().Changed("position") {
					return output.ErrUsageHint("--to and --position move within the project, and cannot be combined with --to-project or --to-folder",
						"Use --to <folder> to move within the project, or --to-project/--to-folder to move to another project")
				}
				return runFamilyFiling(cmd, filesFamily(), basecamp.FilingMove, args, toProject, toFolder, false)
			}
			if to == "" {
				return missingArg(cmd, "--to")
			}
			if len(args) > 1 {
				return output.ErrUsageHint("--to moves one item at a time",
					"Move each with its own files move --to, or move several to another project with --to-project/--to-folder")
			}
			positionSet := cmd.Flags().Changed("position")
			if positionSet && (position < 1 || position > math.MaxInt32) {
				return output.ErrUsage("--position must be a positive integer (1-indexed)")
			}

			app := appctx.FromContext(cmd.Context())
			item, err := parseFilesMoveRef(app, args[0], []string{"documents", "uploads", "vaults"})
			if err != nil {
				return output.ErrUsageHint("files move moves a document, upload, or folder: "+err.Error(),
					"Pass its ID or its URL (…/documents/<id>, …/uploads/<id>, or …/vaults/<id>)")
			}
			folder, err := parseFilesMoveRef(app, to, []string{"vaults"})
			if err != nil {
				return output.ErrUsageHint("--to must be a folder: "+err.Error(), "Pass a folder ID or a folder URL (…/vaults/<id>)")
			}
			itemID, itemProjectID, itemKind := item.id, item.project, item.kind
			folderID, folderProjectID := folder.id, folder.project
			if itemProjectID != "" && folderProjectID != "" && !sameNumericID(itemProjectID, folderProjectID) {
				return output.ErrUsageHint("The folder is in a different project, and --to moves only within a project",
					fmt.Sprintf("Move it to that project with: basecamp files move %d --to-folder %d", itemID, folderID))
			}

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}
			// A pasted URL names its own account. The IDs alone would retarget
			// same-numbered records in the session's account, so refuse a mismatch.
			for _, ref := range []filesMoveRef{item, folder} {
				if ref.account != "" && !accountIDsEqual(ref.account, app.Config.AccountID) {
					return output.ErrUsage(fmt.Sprintf("URL is for account %s, but this session uses account %s", ref.account, app.Config.AccountID))
				}
			}

			if err := refuseMovingAsFile(cmd.Context(), app, itemID); err != nil {
				return err
			}
			exposes, err := checkShowsClients(cmd, app, itemID, folderID, "it and everything in it")
			if err != nil {
				return filesMoveError(err, itemID, folderID)
			}

			var opts *basecamp.MoveToVaultOptions
			if positionSet {
				opts = &basecamp.MoveToVaultOptions{Position: int32(position)} // #nosec G115 -- bounds checked above
			}
			if err := app.Account().Recordings().MoveToVault(cmd.Context(), itemID, folderID, opts); err != nil {
				return mayShowClients(filesMoveError(err, itemID, folderID), exposes)
			}
			itemName := fmt.Sprintf("#%d", itemID)
			if title := fileItemTitle(cmd, app, itemID, itemKind); title != "" {
				itemName = title
			}
			folderName := fmt.Sprintf("folder #%d", folderID)
			folderProject := cmp.Or(folderProjectID, itemProjectID)
			if folder, err := app.Account().Vaults().Get(cmd.Context(), folderID); err == nil {
				if folder.Title != "" {
					folderName = folder.Title
				}
				if folder.Bucket != nil {
					folderProject = strconv.FormatInt(folder.Bucket.ID, 10)
				}
			}

			result := map[string]any{"id": itemID, "status": "moved", "folder_id": folderID}
			summary := fmt.Sprintf("Moved %s into %s", itemName, folderName)
			if positionSet {
				result["position"] = position
				summary += fmt.Sprintf(" at position %d", position)
			}
			if exposes {
				summary += "; " + clientsSeeItNow
			}

			breadcrumbs := []output.Breadcrumb{{
				Action:      "show",
				Cmd:         strings.TrimSpace(fmt.Sprintf("basecamp files show %d %s", itemID, inFlag(folderProject))),
				Description: "View item",
			}}
			if folderProject != "" {
				breadcrumbs = append(breadcrumbs, output.Breadcrumb{
					Action:      "contents",
					Cmd:         fmt.Sprintf("basecamp files list --vault %d --in %s", folderID, folderProject),
					Description: "List folder contents",
				})
			}

			return app.OK(result, output.WithSummary(summary), output.WithBreadcrumbs(breadcrumbs...))
		},
	}

	cmd.Flags().StringVar(&to, "to", "", "Destination folder ID or URL in the same project")
	cmd.Flags().IntVar(&position, "position", 0, "Position in the folder (1-indexed, default: first; past the end means last)")
	addFilesFilingFlags(cmd, "Move", &toProject, &toFolder)
	addVisibleToClientsFlag(cmd, "file")
	cmd.Annotations["agent_notes"] += " " + filesFamily().visibilityNotes()

	return guardFilingFlags(cmd)
}

// filesMoveRef is an ID or URL given to files move, reduced to what the move
// needs. kind, project and account are empty for a bare ID.
type filesMoveRef struct {
	id                     int64
	kind, project, account string
}

// sameNumericID compares two IDs taken from URLs as numbers, so zero-padded
// spellings of one ID agree. An unparsable side never matches.
func sameNumericID(first, second string) bool {
	a, errA := strconv.ParseInt(first, 10, 64)
	b, errB := strconv.ParseInt(second, 10, 64)
	return errA == nil && errB == nil && a == b
}

// parseFilesMoveRef accepts a positive ID, or a URL on a trusted Basecamp host
// naming a single recording of one of the given kinds. The URL router is
// host-agnostic, so the host check is what keeps a look-alike URL from
// retargeting the configured account (as files replace does).
func parseFilesMoveRef(app *appctx.App, arg string, kinds []string) (filesMoveRef, error) {
	var ref filesMoveRef
	idStr := arg
	if urlarg.IsURL(arg) {
		if !hostutil.IsTrustedBasecampHost(arg, app.Config.BaseURL) {
			return ref, errors.New("not a Basecamp URL")
		}
		parsed := urlarg.Parse(arg)
		if parsed == nil || !slices.Contains(kinds, parsed.Type) || parsed.RecordingID == "" {
			return ref, errors.New("the URL names something else")
		}
		idStr, ref.kind, ref.project, ref.account = parsed.RecordingID, parsed.Type, parsed.ProjectID, parsed.AccountID
	}
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || id <= 0 {
		return ref, errors.New("invalid ID")
	}
	ref.id = id
	return ref, nil
}

// fileItemTitle names a Docs & Files item for a summary line. kind is the URL's
// type when the item was given as a URL, so only that lookup runs; a bare ID
// tries each kind in turn. It is best-effort: the move has already happened, so
// a failed lookup leaves the caller to fall back to the ID.
func fileItemTitle(cmd *cobra.Command, app *appctx.App, id int64, kind string) string {
	ctx := cmd.Context()
	if kind == "" || kind == "documents" {
		if doc, err := app.Account().Documents().Get(ctx, id); err == nil {
			return doc.Title
		}
	}
	if kind == "" || kind == "uploads" {
		if upload, err := app.Account().Uploads().Get(ctx, id); err == nil {
			return cmp.Or(upload.Filename, upload.Title)
		}
	}
	if kind == "" || kind == "vaults" {
		if vault, err := app.Account().Vaults().Get(ctx, id); err == nil {
			return vault.Title
		}
	}
	return ""
}

// inFlag spells a project as an --in flag for a breadcrumb, or nothing when the
// project isn't known.
func inFlag(project string) string {
	if project == "" {
		return ""
	}
	return "--in " + project
}

// filesMoveError turns the filing endpoint's refusals into messages that say
// what to change. Only some of its 422s carry a reason, so the hint lists them.
func filesMoveError(err error, itemID, folderID int64) error {
	var sdkErr *basecamp.Error
	if !errors.As(err, &sdkErr) {
		return convertSDKError(err)
	}
	switch sdkErr.Code {
	case basecamp.CodeValidation:
		message := "Basecamp refused the move"
		if sdkErr.Message != "" && sdkErr.Message != "validation error" {
			message += ": " + sdkErr.Message
		}
		return &output.Error{
			Code:       output.CodeValidation,
			Message:    message,
			Hint:       "The destination must be an active folder, the item must be active (not archived, trashed, or a draft), and a folder can't move into one of its own folders",
			HTTPStatus: sdkErr.HTTPStatus,
			Cause:      sdkErr,
		}
	case basecamp.CodeForbidden:
		return &output.Error{
			Code:       output.CodeForbidden,
			Message:    "You don't have permission to move this item",
			Hint:       "This account may limit moving to admins and the person who created the item",
			HTTPStatus: sdkErr.HTTPStatus,
			Cause:      sdkErr,
		}
	case basecamp.CodeNotFound:
		return &output.Error{
			Code:       output.CodeNotFound,
			Message:    "Item or folder not found",
			Hint:       fmt.Sprintf("Check both IDs. --to takes a folder in the item's own project; for a folder in another project use: basecamp files move %d --to-folder %d", itemID, folderID),
			HTTPStatus: sdkErr.HTTPStatus,
			Cause:      sdkErr,
		}
	}
	return convertSDKError(err)
}

func newFilesDownloadCmd(project *string) *cobra.Command {
	var overwrite bool
	var outDir string

	cmd := &cobra.Command{
		Use:   "download <upload-id|url>",
		Short: "Download an uploaded file",
		Long: `Download an uploaded file to the local filesystem.

You can pass either an upload ID, a Basecamp URL, or a storage URL:
  basecamp files download 789 --in my-project
  basecamp files download https://3.basecamp.com/0000123/buckets/456/uploads/789
  basecamp files download "https://storage.3.basecamp.com/123/blobs/abc/download/report.pdf"
  basecamp files download 789 --out ./downloads --in my-project
  basecamp files download 789 --out - --in my-project  # stream to stdout

Storage URLs (from attachments in rich text) are downloaded directly
via the API. No --in flag is needed for storage URLs.

Use --out - to stream the file to stdout (for piping to other commands).

A file of the same name is left alone unless you pass --overwrite. A name that
starts with a dot is saved with an underscore in front.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			app := appctx.FromContext(cmd.Context())

			if err := ensureAccount(cmd, app); err != nil {
				return err
			}

			// Stdout streaming: --out -
			if outDir == "-" {
				if isStorageURL(args[0]) {
					result, err := app.Account().DownloadURL(cmd.Context(), args[0])
					if err != nil {
						return convertSDKError(err)
					}
					defer result.Body.Close()
					_, err = io.Copy(cmd.OutOrStdout(), result.Body)
					return err
				}
				// Upload ID path — resolve project, then stream
				uploadIDStr, urlProjectID, err := extractWithProject(args[0])
				if err != nil {
					return err
				}
				uploadID, err := strconv.ParseInt(uploadIDStr, 10, 64)
				if err != nil {
					return output.ErrUsage("Invalid upload ID")
				}
				if _, err := resolveDownloadProject(cmd, app, urlProjectID, *project); err != nil {
					return err
				}
				result, err := app.Account().Uploads().Download(cmd.Context(), uploadID)
				if err != nil {
					return convertSDKError(err)
				}
				defer result.Body.Close()
				_, err = io.Copy(cmd.OutOrStdout(), result.Body)
				return err
			}

			// Storage URL path: download via SDK (handles URL rewriting, auth, redirects)
			if isStorageURL(args[0]) {
				result, err := app.Account().DownloadURL(cmd.Context(), args[0])
				if err != nil {
					return convertSDKError(err)
				}
				defer result.Body.Close()

				filename, outputPath, bytesWritten, err := writeDownloadToFile(result, outDir, result.Filename, overwrite)
				if err != nil {
					return err
				}

				downloadResult := struct {
					URL      string `json:"url"`
					Filename string `json:"filename"`
					Path     string `json:"path"`
					ByteSize int64  `json:"byte_size"`
				}{
					URL:      args[0],
					Filename: filename,
					Path:     outputPath,
					ByteSize: bytesWritten,
				}

				return app.OK(downloadResult,
					output.WithSummary(fmt.Sprintf("Downloaded %s (%d bytes)", filename, bytesWritten)),
				)
			}

			// Upload ID path: two-step download via SDK
			uploadIDStr, urlProjectID, err := extractWithProject(args[0])
			if err != nil {
				return err
			}

			uploadID, err := strconv.ParseInt(uploadIDStr, 10, 64)
			if err != nil {
				return output.ErrUsage("Invalid upload ID")
			}

			resolvedProjectID, err := resolveDownloadProject(cmd, app, urlProjectID, *project)
			if err != nil {
				return err
			}

			// Download the file
			result, err := app.Account().Uploads().Download(cmd.Context(), uploadID)
			if err != nil {
				return convertSDKError(err)
			}
			defer result.Body.Close()

			fallback := fmt.Sprintf("upload-%d", uploadID)
			filename, outputPath, bytesWritten, err := writeDownloadToFile(result, outDir, fallback, overwrite)
			if err != nil {
				return err
			}

			// Build result for output
			downloadResult := struct {
				UploadID  int64  `json:"upload_id"`
				Filename  string `json:"filename"`
				Path      string `json:"path"`
				ByteSize  int64  `json:"byte_size"`
				ProjectID string `json:"project_id"`
			}{
				UploadID:  uploadID,
				Filename:  filename,
				Path:      outputPath,
				ByteSize:  bytesWritten,
				ProjectID: resolvedProjectID,
			}

			return app.OK(downloadResult,
				output.WithSummary(fmt.Sprintf("Downloaded %s (%d bytes)", filename, bytesWritten)),
				output.WithBreadcrumbs(
					output.Breadcrumb{
						Action:      "show",
						Cmd:         fmt.Sprintf("basecamp files show %d --in %s", uploadID, resolvedProjectID),
						Description: "View upload details",
					},
				),
			)
		},
	}

	cmd.Flags().StringVarP(&outDir, "out", "o", "", "Output directory (default: current directory)")
	cmd.Flags().BoolVar(&overwrite, "overwrite", false, "Replace a file of the same name")

	// --out - means stream to stdout — exempt from the stdin dash guard.
	allowDash(cmd, "flag:out")

	return cmd
}

// saveDownload writes body to path, creating parent directories if needed. It
// refuses a path that already exists, symlinks included, unless overwrite is
// set; then the finished download takes the path's place, so a symlink is
// replaced rather than followed. A download that fails leaves nothing behind.
func saveDownload(path string, body io.Reader, overwrite bool) (written int64, err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, fmt.Errorf("failed to create output file: %w", err)
	}

	dest, mode := path, os.FileMode(0o666)
	if overwrite {
		dest = filepath.Join(dir, ".basecamp-download-"+rand.Text())
		// A private file stays private. An executable one doesn't pass that on.
		if old, err := os.Lstat(path); err == nil && old.Mode().IsRegular() {
			mode &= old.Mode().Perm()
		}
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode) //nolint:gosec // G304: the path the user asked to save to
	if err != nil {
		return 0, fmt.Errorf("failed to create output file: %w", err)
	}

	mine, statErr := f.Stat()
	written, err = io.Copy(f, body)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil && overwrite {
		err = os.Rename(dest, path)
	}
	if err != nil {
		// Something else may have put its own file there since.
		if now, lstatErr := os.Lstat(dest); statErr == nil && lstatErr == nil && os.SameFile(mine, now) {
			_ = os.Remove(dest)
		}
		return 0, fmt.Errorf("failed to write file: %w", err)
	}
	return written, nil
}

// downloadFilename turns the name a file has in Basecamp into the name it is
// saved under: a single path element that is never hidden. A leading dot gets
// an underscore in front.
func downloadFilename(name string) string {
	name = filepath.Base(name)
	if strings.Trim(name, ".") == "" || name == string(filepath.Separator) {
		return "download"
	}
	if strings.HasPrefix(name, ".") {
		return "_" + name
	}
	return name
}

// writeDownloadToFile writes a DownloadResult to a file in outDir, using
// result.Filename if available, otherwise fallbackName. Returns the sanitized
// filename, output path, and bytes written. An existing file is left alone
// unless overwrite is set.
func writeDownloadToFile(result *basecamp.DownloadResult, outDir, fallbackName string, overwrite bool) (filename, outputPath string, written int64, err error) {
	dir := outDir
	if dir == "" {
		dir = "."
	}

	filename = result.Filename
	if filename == "" {
		filename = fallbackName
	}
	filename = downloadFilename(filename)
	outputPath = filepath.Join(dir, filename)

	// Verify the resolved path is within dir to prevent traversal attacks
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", "", 0, fmt.Errorf("failed to resolve output directory: %w", err)
	}
	absPath, err := filepath.Abs(outputPath)
	if err != nil {
		return "", "", 0, fmt.Errorf("failed to resolve output path: %w", err)
	}
	if !strings.HasPrefix(absPath, absDir+string(filepath.Separator)) {
		return "", "", 0, output.ErrUsage("Invalid filename: path traversal detected")
	}

	written, err = saveDownload(outputPath, result.Body, overwrite)
	if !overwrite && errors.Is(err, fs.ErrExist) {
		return "", "", 0, output.ErrUsageHint(
			fmt.Sprintf("%s already exists", outputPath),
			"Pass --overwrite to replace it, or --out <dir> to save somewhere else",
		)
	}
	if err != nil {
		return "", "", 0, err
	}
	return filename, outputPath, written, nil
}

// resolveDownloadProject resolves a project ID for file download commands
// using the standard precedence: URL-extracted > --project flag > global flag
// > config > interactive fallback. Returns the resolved project ID.
func resolveDownloadProject(cmd *cobra.Command, app *appctx.App, urlProjectID, flagProject string) (string, error) {
	projectID := urlProjectID
	if projectID == "" {
		projectID = flagProject
	}
	if projectID == "" {
		projectID = app.Flags.Project
	}
	if projectID == "" {
		projectID = app.Config.ProjectID
	}
	if projectID == "" {
		if err := ensureProject(cmd, app); err != nil {
			return "", err
		}
		projectID = app.Config.ProjectID
	}
	resolved, _, err := app.Names.ResolveProject(cmd.Context(), projectID)
	if err != nil {
		return "", err
	}
	return resolved, nil
}

// isStorageURL returns true if the argument looks like a Basecamp storage blob URL.
func isStorageURL(arg string) bool {
	u, err := url.Parse(arg)
	if err != nil {
		return false
	}
	return u.Scheme == "https" &&
		strings.HasSuffix(u.Hostname(), ".basecamp.com") &&
		strings.HasPrefix(u.Hostname(), "storage.") &&
		strings.Contains(u.Path, "/blobs/") &&
		strings.Contains(u.Path, "/download/")
}

// humanSize formats bytes as a human-readable string (e.g., "9.1mb").
func humanSize(bytes int64) string {
	switch {
	case bytes >= 1_000_000_000:
		return fmt.Sprintf("%.1fgb", float64(bytes)/1_000_000_000)
	case bytes >= 1_000_000:
		return fmt.Sprintf("%.1fmb", float64(bytes)/1_000_000)
	case bytes >= 1_000:
		return fmt.Sprintf("%.1fkb", float64(bytes)/1_000)
	default:
		return fmt.Sprintf("%db", bytes)
	}
}

// getVaultID retrieves the root vault ID from a project's dock, handling multi-dock projects.
func getVaultID(cmd *cobra.Command, app *appctx.App, projectID *string) (string, error) {
	return getProjectToolID(cmd, app, projectID, "vault", "", "vault", "vault")
}

var filesCopyHelp = filingHelp{
	use:   "copy <id|url>...",
	short: "Copy documents, files or folders to Docs & Files in this or another project",
	long: `Copy documents, uploads, cloud files, Google documents or folders into a
project's Docs & Files, as the web's Copy… does. The originals stay where they
are; a folder is copied with everything in it.

With no destination, each copy goes into the folder its original is in:
  basecamp files copy 789
  basecamp files copy 789 --to-project "Marketing"
  basecamp files copy 789 --to-project "Marketing" --to-folder "Contracts"
  basecamp files copy 789 --to-folder https://3.basecamp.com/0000123/buckets/456/vaults/999
  basecamp files copy 789 790 791 --to-project "Marketing" --include-comments

--to-folder takes a folder ID or URL anywhere, or with --to-project the title of
a folder at the top of that project's Docs & Files. Several IDs are copied one
by one, as the web's bulk Copy… does. Basecamp makes each copy in the
background; the command waits and shows the new items.

An item hidden from clients is copied into a folder they can see only with
--visible-to-clients.`,
	notes: "Without --to-project/--to-folder each copy goes into its original's own folder. " +
		"--to-project <project> (ID or name) copies into the top of that project's Docs & Files; --to-folder <id|url> picks any folder, nested ones included, and --to-folder <title> with --to-project a top-level folder. " +
		"Output is the new item (several: a list); data.id is the copy and data.source_id the original. " +
		"Several IDs are copied one by one, and naming one item twice (even by its old and new id) is refused before any is copied. If any is not copied the command exits non-zero and reports each: copy again only the ones it says Basecamp refused, never one it reports copied, not read back or not settled, since that makes another copy. " +
		"Never re-run a copy that reported in_progress or a may-have-started error: each run makes another copy; check an in_progress one with basecamp filings show <filing id>. " +
		"--vault/--folder name a folder to list and are refused here; use --to-folder.",
}

// newFilesCopyCmd copies Docs & Files items, one filing each.
func newFilesCopyCmd() *cobra.Command {
	cmd := newFilingCmd(filesFamily(), basecamp.FilingCopy, filesCopyHelp, true)
	cmd.Flags().Lookup("to-folder").Usage = "Copy into this folder (ID or URL, or with --to-project a top-level folder's title)"
	return cmd
}

// addFilesFilingFlags adds --to-project and --to-folder, which name the Docs &
// Files and folder items go into.
func addFilesFilingFlags(cmd *cobra.Command, verb string, toProject, toFolder *string) {
	addFamilyFilingFlags(cmd, filesFamily(), verb, toProject, toFolder)
	cmd.Flags().Lookup("to-folder").Usage = verb + " into this folder in another project (ID or URL, or with --to-project a top-level folder's title)"
}

// fileKinds are the Docs & Files items the web moves and copies, with the URL
// kind that names each and its own read.
var fileKinds = []struct {
	typ, urlKind string
	get          func(ctx context.Context, app *appctx.App, id int64) (any, filingSource, error)
}{
	{"Document", "documents", func(ctx context.Context, app *appctx.App, id int64) (any, filingSource, error) {
		d, err := app.Account().Documents().Get(ctx, id)
		if err != nil {
			return nil, filingSource{}, err
		}
		return d, filingSource{id: d.ID, typ: d.Type, status: string(d.Status), title: d.Title, bucket: d.Bucket, parent: d.Parent}, nil
	}},
	{"Upload", "uploads", func(ctx context.Context, app *appctx.App, id int64) (any, filingSource, error) {
		u, err := app.Account().Uploads().Get(ctx, id)
		if err != nil {
			return nil, filingSource{}, err
		}
		return u, filingSource{id: u.ID, typ: u.Type, status: string(u.Status), title: cmp.Or(u.Filename, u.Title), bucket: u.Bucket, parent: u.Parent}, nil
	}},
	{"Vault", "vaults", func(ctx context.Context, app *appctx.App, id int64) (any, filingSource, error) {
		v, err := app.Account().Vaults().Get(ctx, id)
		if err != nil {
			return nil, filingSource{}, err
		}
		return v, filingSource{id: v.ID, typ: v.Type, status: string(v.Status), title: v.Title, bucket: v.Bucket, parent: v.Parent}, nil
	}},
	{"CloudFile", "cloud_files", func(ctx context.Context, app *appctx.App, id int64) (any, filingSource, error) {
		c, err := app.Account().CloudFiles().Get(ctx, id)
		if err != nil {
			return nil, filingSource{}, err
		}
		return c, filingSource{id: c.ID, typ: c.Type, status: string(c.Status), title: c.Title, bucket: c.Bucket, parent: c.Parent}, nil
	}},
	{"GoogleDocument", "google_documents", func(ctx context.Context, app *appctx.App, id int64) (any, filingSource, error) {
		g, err := app.Account().GoogleDocuments().Get(ctx, id)
		if err != nil {
			return nil, filingSource{}, err
		}
		return g, filingSource{id: g.ID, typ: g.Type, status: string(g.Status), title: g.Title, bucket: g.Bucket, parent: g.Parent}, nil
	}},
}

// fileShowTypes names each Docs & Files type as files show reports it.
var fileShowTypes = map[string]string{
	"Document":       "document",
	"Upload":         "upload",
	"Vault":          "vault",
	"CloudFile":      "cloud_file",
	"GoogleDocument": "google_document",
}

// getFileItem reads a Docs & Files item of any kind by ID, trying each kind's
// read until one returns a record of its own kind. Only a not-found moves on:
// any other failure is the answer.
func getFileItem(ctx context.Context, app *appctx.App, id int64) (any, filingSource, error) {
	var other filingSource
	var otherRecord any
	var lastErr error
	for _, kind := range fileKinds {
		record, src, err := kind.get(ctx, app, id)
		if err != nil {
			var sdkErr *basecamp.Error
			if errors.As(err, &sdkErr) && sdkErr.Code == basecamp.CodeNotFound {
				lastErr = err
				continue
			}
			return nil, filingSource{}, err
		}
		if src.typ == kind.typ {
			return record, src, nil
		}
		other, otherRecord = src, record
	}
	if otherRecord != nil {
		return otherRecord, other, nil
	}
	return nil, filingSource{}, lastErr
}

// docsAndFiles is a project's Docs & Files, which items are filed into.
func docsAndFiles() filingContainer {
	return filingContainer{
		dockName: "vault",
		noun:     "Docs & Files",
		plural:   "Docs & Files tools",
		flag:     "--to-folder",
		urlKind:  "vaults",
		urlShape: "…/vaults/<id>",
		get: func(ctx context.Context, app *appctx.App, id int64) (filingTarget, error) {
			return filesFolderTarget(ctx, app, id)
		},
	}
}

// filesFamily is how documents, uploads, cloud files, Google documents and
// folders move and copy between projects' Docs & Files.
func filesFamily() filingFamily {
	return filingFamily{
		noun:     "file",
		group:    "basecamp files",
		types:    []string{"Document", "Upload", "Vault", "CloudFile", "GoogleDocument"},
		urlKinds: []string{"documents", "uploads", "vaults", "cloud_files", "google_documents"},
		urlShape: "…/documents/<id>, …/uploads/<id>, …/vaults/<id>, …/cloud_files/<id> or …/google_documents/<id>",
		into:     docsAndFiles(),
		follows:  "folder",
		get:      getFileItem,
		resolve:  resolveFilesTarget,
		own: func(ctx context.Context, app *appctx.App, src filingSource) (filingTarget, error) {
			if src.parent == nil {
				return filingTarget{}, output.ErrUsageHint(
					fmt.Sprintf("Could not tell which folder file #%d is in", src.id),
					"Name the destination with --to-project <project> or --to-folder <id|url>",
				)
			}
			return filesFolderTarget(ctx, app, src.parent.ID)
		},
		alreadyThere: func(src filingSource, target filingTarget) error {
			if src.bucket == nil || src.bucket.ID != target.projectID {
				return nil
			}
			folder := cmp.Or(target.parentID, target.id)
			return output.ErrUsageHint(
				fmt.Sprintf("File #%d is already in %s, where --to-project or --to-folder would give it a new ID", src.id, target.projectName),
				fmt.Sprintf("Move it to that folder and keep its ID with: basecamp files move %d --to %d", src.id, folder),
			)
		},
		crumbs: func(id, projectID int64) []output.Breadcrumb {
			return []output.Breadcrumb{{
				Action:      "show",
				Cmd:         fmt.Sprintf("basecamp files show %d --in %d", id, projectID),
				Description: "View the item",
			}}
		},
	}
}

// resolveFilesTarget finds the Docs & Files destination: a project's Docs &
// Files, any folder by ID or URL (sent as parent_id inside its project's Docs
// & Files), or a folder at the top of the project's Docs & Files by title.
func resolveFilesTarget(cmd *cobra.Command, app *appctx.App, toProject, toFolder string) (filingTarget, error) {
	if toFolder == "" {
		return resolveFilingTarget(cmd, app, docsAndFiles(), toProject, "")
	}

	var urlProjectID, url string
	if urlarg.IsURL(toFolder) {
		ref, err := parseFilingRef(app, toFolder, "folder", "vaults", "…/vaults/<id>")
		if err != nil {
			return filingTarget{}, err
		}
		url = toFolder
		toFolder, urlProjectID = strconv.FormatInt(ref.id, 10), ref.project
	}

	// A folder title can be all digits ("2026"), so with --to-project a number
	// that names no folder is looked up as a title. A URL names only an id.
	if isNumericID(toFolder) {
		id, _ := strconv.ParseInt(toFolder, 10, 64)
		target, err := filesFolderTarget(cmd.Context(), app, id)
		if err != nil && output.AsError(err).Code == output.CodeNotFound {
			switch {
			case url != "":
				return filingTarget{}, filingURLNotFound("--to-folder", "folder", url, "",
					"Pass the folder's current URL or ID, or its title with --to-project")
			case toProject != "":
				return filesFolderByTitle(cmd, app, toProject, toFolder)
			}
		}
		if err != nil {
			return filingTarget{}, err
		}
		if urlProjectID != "" && !sameNumericID(urlProjectID, strconv.FormatInt(target.projectID, 10)) {
			return filingTarget{}, output.ErrUsage(fmt.Sprintf("The --to-folder URL names project %s, but folder %d is in project %d", urlProjectID, id, target.projectID))
		}
		if toProject != "" {
			projectID, _, err := app.Names.ResolveProject(cmd.Context(), toProject)
			if err != nil {
				return filingTarget{}, err
			}
			if !sameNumericID(projectID, strconv.FormatInt(target.projectID, 10)) {
				return filingTarget{}, output.ErrUsageHint(
					fmt.Sprintf("Folder %d is in project %d, but --to-project points at project %s", id, target.projectID, projectID),
					"Drop --to-project, since the folder names its own project",
				)
			}
		}
		return target, nil
	}

	return filesFolderByTitle(cmd, app, toProject, toFolder)
}

// filesFolderByTitle finds a folder at the top of a project's Docs & Files by
// title, or the Docs & Files itself. A folder can share the Docs & Files'
// title, so the Docs & Files is one of the candidates, not a match that wins.
func filesFolderByTitle(cmd *cobra.Command, app *appctx.App, toProject, toFolder string) (filingTarget, error) {
	root, err := resolveFilingTarget(cmd, app, docsAndFiles(), toProject, "")
	if err != nil {
		return filingTarget{}, err
	}
	folders, err := app.Account().Vaults().List(cmd.Context(), root.id, nil)
	if err != nil {
		return filingTarget{}, convertSDKError(err)
	}
	var named []basecamp.Vault
	if strings.EqualFold(toFolder, root.title) {
		named = append(named, basecamp.Vault{ID: root.id, Title: root.title})
	}
	for _, folder := range folders.Vaults {
		if strings.EqualFold(folder.Title, toFolder) {
			named = append(named, folder)
		}
	}
	switch len(named) {
	case 1:
		if named[0].ID != root.id {
			root.parentID, root.parentTitle, root.appURL = named[0].ID, named[0].Title, named[0].AppURL
		}
		return root, nil
	case 0:
		titles := make([]string, len(folders.Vaults))
		for i, folder := range folders.Vaults {
			titles[i] = fmt.Sprintf("%d (%s)", folder.ID, folder.Title)
		}
		hint := "Pass a nested folder's ID or URL"
		if len(titles) > 0 {
			hint = fmt.Sprintf("Folders at the top: %s. Pass a nested folder's ID or URL", strings.Join(titles, ", "))
		}
		return filingTarget{}, output.ErrUsageHint(
			fmt.Sprintf("No folder %q at the top of %s's Docs & Files", toFolder, root.projectName), hint)
	default:
		lines := make([]string, len(named))
		for i, folder := range named {
			lines[i] = fmt.Sprintf("  %d  %s", folder.ID, folder.Title)
			if folder.ID == root.id {
				lines[i] += " (the top of Docs & Files)"
			}
		}
		return filingTarget{}, &output.Error{
			Code:    output.CodeAmbiguous,
			Message: fmt.Sprintf("%s's Docs & Files has %d places called %q", root.projectName, len(named), toFolder),
			Hint:    "Specify one with --to-folder <id>:\n" + strings.Join(lines, "\n"),
		}
	}
}

// filesFolderTarget is a folder as a filing destination: the Docs & Files on
// its project's dock it is in, with the folder as parent_id unless it is that
// Docs & Files itself.
func filesFolderTarget(ctx context.Context, app *appctx.App, folderID int64) (filingTarget, error) {
	folder, err := app.Account().Vaults().Get(ctx, folderID)
	if err != nil {
		return filingTarget{}, convertSDKError(err)
	}
	if folder.Bucket == nil {
		return filingTarget{}, output.ErrNotFound("folder", strconv.FormatInt(folderID, 10))
	}
	projectID := strconv.FormatInt(folder.Bucket.ID, 10)
	enabled, all, err := getDockTools(ctx, app, projectID, "vault")
	if err != nil {
		return filingTarget{}, err
	}
	docked := func(id int64) bool {
		return slices.ContainsFunc(enabled, func(tool DockTool) bool { return tool.ID == id })
	}

	if docked(folder.ID) {
		return bucketTarget(folder.ID, folder.Title, folder.AppURL, folder.Bucket), nil
	}
	parent := folder.Parent
	for range 32 {
		if parent == nil || parent.Type != "Vault" {
			break
		}
		if docked(parent.ID) {
			target := bucketTarget(parent.ID, parent.Title, parent.AppURL, folder.Bucket)
			target.parentID, target.parentTitle, target.appURL = folder.ID, folder.Title, folder.AppURL
			return target, nil
		}
		above, err := app.Account().Vaults().Get(ctx, parent.ID)
		if err != nil {
			return filingTarget{}, convertSDKError(err)
		}
		parent = above.Parent
	}
	return filingTarget{}, noFilingContainerError(docsAndFiles(), all, projectID, folder.Bucket.Name)
}
