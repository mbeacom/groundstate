// Package rewrite replaces a workspace's HCP binding (`cloud {}` or
// `backend "remote"`) with the target `backend "azurerm"` block, editing
// HCL in place with hclwrite so comments and formatting survive (spec §3,
// ADR-0005). It never touches state.
package rewrite

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/hashicorp/hcl/v2/hclwrite"
	"github.com/zclconf/go-cty/cty"

	"github.com/mbeacom/groundstate/internal/target/azure"
)

// Outcome of planning a rewrite.
type Outcome string

const (
	// OutcomeRewrite means files will change.
	OutcomeRewrite Outcome = "rewrite"
	// OutcomeNoop means the config already has exactly the target backend.
	OutcomeNoop Outcome = "noop"
	// OutcomeBlocked means a human must decide; nothing is written.
	OutcomeBlocked Outcome = "blocked"
)

// NewFileName is used when the workspace has no terraform block at all.
const NewFileName = "backend.tf"

// FileChange records one file, by hash only (evidence is value-free).
type FileChange struct {
	Path   string `json:"path"` // relative to the workspace dir, slash-separated
	Before string `json:"sha256Before,omitempty"`
	After  string `json:"sha256After"`
}

// Result is the plan for one workspace directory.
type Result struct {
	Outcome Outcome `json:"outcome"`
	Reason  string  `json:"reason"`
	// Replaced is what was replaced: "cloud", "backend \"remote\"", or "" when
	// a backend block was added to a config that had none (VCS-driven).
	Replaced string       `json:"replaced,omitempty"`
	Files    []FileChange `json:"files,omitempty"`
	// Warnings are things that will break once HCP is gone but that
	// rewrite does not change (they need a human).
	Warnings []string `json:"warnings,omitempty"`

	contents map[string][]byte // new contents, keyed like FileChange.Path
}

type parsed struct {
	rel  string
	src  []byte
	file *hclwrite.File
}

// binding is one backend-ish block found inside a terraform block.
type binding struct {
	f     *parsed
	block *hclwrite.Block
	kind  string // "cloud", or the backend label
}

// Plan computes the rewrite for dir without writing anything. workspace is
// the manifest workspace name, used to warn when the HCP binding names a
// different workspace.
func Plan(dir string, cfg azure.BackendConfig, workspace string) (Result, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return Result{}, err
	}
	var files []*parsed
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			continue
		}
		if strings.HasSuffix(name, ".tofu") || strings.HasSuffix(name, ".tofu.json") {
			// OpenTofu loads these and a .tofu file overrides the .tf of the
			// same name; editing only the .tf side could be silently ignored.
			return blocked(name + " is OpenTofu-specific configuration; rewrite it by hand"), nil
		}
		isConfig := strings.HasSuffix(name, ".tf") || strings.HasSuffix(name, ".tf.json")
		if isConfig && e.Type()&os.ModeSymlink != 0 {
			// Editing through or around a symlink could change another
			// directory's config, or miss a binding.
			return blocked(name + " is a symlink; rewrite it by hand"), nil
		}
		if !e.Type().IsRegular() {
			continue
		}
		if strings.HasSuffix(name, ".tf.json") {
			// hclwrite cannot edit JSON syntax; refuse rather than guess.
			if b, err := os.ReadFile(filepath.Join(dir, name)); err == nil && strings.Contains(string(b), `"terraform"`) {
				return blocked(fmt.Sprintf("%s may hold a terraform block; JSON configuration must be rewritten by hand", name)), nil
			}
			continue
		}
		if !strings.HasSuffix(name, ".tf") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return Result{}, err
		}
		f, diags := hclwrite.ParseConfig(src, name, hcl.InitialPos)
		if diags.HasErrors() {
			return blocked(fmt.Sprintf("%s does not parse as HCL", name)), nil
		}
		files = append(files, &parsed{rel: name, src: src, file: f})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].rel < files[j].rel })
	if len(files) == 0 {
		return blocked("no .tf files in the workspace directory"), nil
	}

	var bindings []binding
	var firstTF *binding // first terraform block, for VCS-driven configs
	var warnings []string
	for _, f := range files {
		for _, b := range f.file.Body().Blocks() {
			switch b.Type() {
			case "terraform":
				if firstTF == nil {
					firstTF = &binding{f: f, block: b}
				}
				for _, inner := range b.Body().Blocks() {
					switch inner.Type() {
					case "cloud":
						bindings = append(bindings, binding{f, inner, "cloud"})
					case "backend":
						label := ""
						if l := inner.Labels(); len(l) == 1 {
							label = l[0]
						}
						bindings = append(bindings, binding{f, inner, label})
					}
				}
			case "data":
				if l := b.Labels(); len(l) == 2 && l[0] == "terraform_remote_state" {
					if v, ok := literal(b.Body().GetAttribute("backend")); ok && v == "remote" {
						warnings = append(warnings, fmt.Sprintf("%s: data.terraform_remote_state.%s reads from HCP (backend \"remote\")", f.rel, l[1]))
					}
				}
				if l := b.Labels(); len(l) == 2 && l[0] == "tfe_outputs" {
					warnings = append(warnings, fmt.Sprintf("%s: data.tfe_outputs.%s reads from HCP", f.rel, l[1]))
				}
			}
		}
	}

	if len(bindings) > 1 {
		return blocked(fmt.Sprintf("%d cloud/backend blocks found; expected at most one", len(bindings))), nil
	}

	var res Result
	switch {
	case len(bindings) == 1 && bindings[0].kind == "azurerm":
		if matches(bindings[0].block, cfg) {
			return Result{Outcome: OutcomeNoop, Reason: "already uses the target azurerm backend", Warnings: warnings}, nil
		}
		return blocked("an azurerm backend block exists but does not match the manifest target"), nil
	case len(bindings) == 1 && (bindings[0].kind == "cloud" || bindings[0].kind == "remote"):
		b := bindings[0]
		name, why := boundWorkspace(b.block)
		if why != "" {
			return blocked(why), nil
		}
		if name != workspace {
			warnings = append(warnings, fmt.Sprintf("%s binds HCP workspace %q but the manifest workspace is %q; check its path", b.f.rel, name, workspace))
		}
		res.Replaced = "cloud"
		if b.kind == "remote" {
			res.Replaced = `backend "remote"`
		}
		setAzurerm(b.block, cfg)
		res.Reason = "replaced " + res.Replaced + ` with backend "azurerm"`
		res.contents = map[string][]byte{b.f.rel: hclwrite.Format(b.f.file.Bytes())}
	case len(bindings) == 1:
		return blocked(fmt.Sprintf("backend %q is not an HCP binding; groundstate only migrates from HCP Terraform", bindings[0].kind)), nil
	case firstTF != nil:
		// VCS-driven HCP workspaces often have no cloud block at all.
		tb := firstTF.block.Body()
		tb.AppendNewline()
		setAttrs(tb.AppendNewBlock("backend", []string{"azurerm"}).Body(), cfg)
		res.Reason = `added backend "azurerm" to the existing terraform block (no HCP binding in config)`
		res.contents = map[string][]byte{firstTF.f.rel: hclwrite.Format(firstTF.f.file.Bytes())}
	default:
		if _, err := os.Lstat(filepath.Join(dir, NewFileName)); err == nil {
			return blocked(NewFileName + " exists but holds no terraform block; add the backend by hand"), nil
		}
		res.Reason = "created " + NewFileName + " (no terraform block in config)"
		res.contents = map[string][]byte{NewFileName: azure.BackendHCL(cfg)}
	}

	for rel, after := range res.contents {
		warnings = append(warnings, staleComments(rel, after)...)
	}
	res.Outcome, res.Warnings = OutcomeRewrite, warnings
	for rel, after := range res.contents {
		// The result must still be valid HCL before anything is written.
		if _, diags := hclsyntax.ParseConfig(after, rel, hcl.InitialPos); diags.HasErrors() {
			return Result{}, fmt.Errorf("internal error: rewritten %s does not parse", rel)
		}
		fc := FileChange{Path: rel, After: hash(after)}
		for _, f := range files {
			if f.rel == rel {
				fc.Before = hash(f.src)
			}
		}
		res.Files = append(res.Files, fc)
	}
	return res, nil
}

// Apply writes the planned contents into dir atomically per file (temp file
// in the same directory, then rename), keeping each file's mode.
func Apply(dir string, r Result) error {
	if r.Outcome != OutcomeRewrite {
		return nil
	}
	for _, fc := range r.Files {
		dst := filepath.Join(dir, filepath.FromSlash(fc.Path))
		mode := os.FileMode(0o644)
		if fi, err := os.Stat(dst); err == nil {
			mode = fi.Mode().Perm()
		}
		tmp, err := os.CreateTemp(dir, ".groundstate-rewrite-*")
		if err != nil {
			return err
		}
		if _, err := tmp.Write(r.contents[fc.Path]); err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
			return err
		}
		if err := tmp.Chmod(mode); err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
			return err
		}
		if err := tmp.Close(); err != nil {
			os.Remove(tmp.Name())
			return err
		}
		if err := os.Rename(tmp.Name(), dst); err != nil {
			os.Remove(tmp.Name())
			return err
		}
	}
	return nil
}

// Contents returns the planned new content of rel (for dry runs and tests).
func (r Result) Contents(rel string) []byte { return r.contents[rel] }

func blocked(reason string) Result { return Result{Outcome: OutcomeBlocked, Reason: reason} }

// setAzurerm turns b into `backend "azurerm"` with exactly the target
// arguments, in place, so its position in the file is kept.
func setAzurerm(b *hclwrite.Block, cfg azure.BackendConfig) {
	b.SetType("backend")
	b.SetLabels([]string{"azurerm"})
	body := b.Body()
	body.Clear()
	// Clear also drops the newline after "{"; without it the first
	// argument lands on the brace line, which is invalid HCL.
	body.AppendNewline()
	setAttrs(body, cfg)
}

func setAttrs(body *hclwrite.Body, cfg azure.BackendConfig) {
	body.SetAttributeValue("storage_account_name", cty.StringVal(cfg.StorageAccount))
	body.SetAttributeValue("container_name", cty.StringVal(cfg.Container))
	body.SetAttributeValue("key", cty.StringVal(cfg.Key))
	body.SetAttributeValue("use_azuread_auth", cty.True)
}

// boundWorkspace returns the single HCP workspace a cloud/remote block binds,
// or a reason to block. prefix (remote) and tags (cloud) bind several
// workspaces through CLI workspace selection, and a missing name means the
// workspace is chosen at run time (TF_WORKSPACE); one azurerm key cannot
// stand for either without guessing.
func boundWorkspace(b *hclwrite.Block) (string, string) {
	var ws *hclwrite.Block
	for _, inner := range b.Body().Blocks() {
		if inner.Type() == "workspaces" {
			ws = inner
		}
	}
	if ws == nil {
		return "", "the HCP binding has no workspaces block; the workspace is chosen at run time (TF_WORKSPACE)"
	}
	body := ws.Body()
	if body.GetAttribute("prefix") != nil || body.GetAttribute("tags") != nil {
		return "", "the HCP binding uses workspaces prefix/tags, so one config serves several HCP workspaces; split them by hand"
	}
	name, ok := literal(body.GetAttribute("name"))
	if !ok {
		return "", "the HCP binding has no literal workspaces.name"
	}
	return name, ""
}

// matches reports whether an existing azurerm block targets cfg. Only
// literal values count: anything computed or partial needs a human.
func matches(b *hclwrite.Block, cfg azure.BackendConfig) bool {
	body := b.Body()
	for name, want := range map[string]string{
		"storage_account_name": cfg.StorageAccount,
		"container_name":       cfg.Container,
		"key":                  cfg.Key,
	} {
		if got, ok := literal(body.GetAttribute(name)); !ok || got != want {
			return false
		}
	}
	return true
}

// literal returns the value of a string-literal attribute.
func literal(a *hclwrite.Attribute) (string, bool) {
	if a == nil {
		return "", false
	}
	src := a.Expr().BuildTokens(nil).Bytes()
	expr, diags := hclsyntax.ParseExpression(src, "", hcl.InitialPos)
	if diags.HasErrors() {
		return "", false
	}
	v, diags := expr.Value(nil)
	if diags.HasErrors() || !v.Type().Equals(cty.String) || v.IsNull() || !v.IsKnown() {
		return "", false
	}
	return v.AsString(), true
}

func hash(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// hcpMention matches comment text that refers to HCP Terraform by any of its
// names. The acronyms need word boundaries so tfe_outputs or "tfc" inside a
// longer word do not count.
var hcpMention = regexp.MustCompile(`(?i)\b(hcp|terraform cloud|terraform enterprise|tfc|tfe)\b|app\.terraform\.io`)

// staleComments reports, by file and line only, comments in a rewritten file
// that mention HCP Terraform: rewrite keeps every comment, so one like "State
// lives in HCP Terraform." stays and becomes false. Comments are the author's
// text, so rewrite flags them rather than deleting them, and the warning never
// quotes them (evidence stays value-free).
func staleComments(rel string, src []byte) []string {
	toks, _ := hclsyntax.LexConfig(src, rel, hcl.InitialPos)
	var out []string
	for _, t := range toks {
		if t.Type == hclsyntax.TokenComment && hcpMention.Match(t.Bytes) {
			out = append(out, fmt.Sprintf("%s:%d: a comment mentions HCP Terraform and may now be false; review it", rel, t.Range.Start.Line))
		}
	}
	return out
}
