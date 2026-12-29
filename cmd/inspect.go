package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/compare"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/image/ext3"
	"github.com/condatainer/condatainer/internal/image/freeze"
	"github.com/condatainer/condatainer/internal/image/sif"
	"github.com/condatainer/condatainer/internal/image/squashfs"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/toolpath"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
	"github.com/spf13/cobra"
)

// inspectHelp is the help body for 'inspect'.
const inspectHelp = `Show details about an installed overlay or an overlay file.

- What it holds, and the environment variables it sets
- The packages or the recipe it was built from
- Its size, and the free space and owner of an .img

--validate finds a .sqf that was damaged or changed after its build.
- An overlay of Conda packages, or from a .def, is only checked for damage.`

// inspectExample is the example block for 'inspect'.
const inspectExample = `  condatainer inspect samtools/1.22          # An installed overlay
  condatainer inspect samtools/1.22@9f2c1ab  # One build, from store list
  condatainer inspect env.img                # A file`

var inspectCmd = &cobra.Command{
	Use:               "inspect [flags] <overlay>",
	Short:             "Show details about an overlay",
	Long:              inspectHelp,
	Example:           inspectExample,
	Args:              cobra.ExactArgs(1),
	SilenceUsage:      true,
	ValidArgsFunction: completeOverlayArg,
	RunE:              runInspect,
}

func init() {
	rootCmd.AddCommand(inspectCmd)
	inspectCmd.Flags().Bool("validate", false, "Also read and check every file of a .sqf, which takes longer")
	jsonFlag(inspectCmd.Flags(), &inspectJSON)
}

var inspectJSON bool

// inspectedFile is the file an argument of 'inspect' names: a file, an installed name, or one build as <name>@<identity>.
//   - An overlay file may have an @ in its name, as a store entry does, so a path is never read as an address.
func inspectedFile(ctx context.Context, arg string) (string, error) {
	if !strings.Contains(arg, "@") || utils.IsOverlay(arg) || utils.IsSif(arg) || utils.FileExists(arg) || utils.DirExists(arg) {
		return installedOverlayFile(ctx, arg)
	}
	if strings.HasSuffix(arg, "@") {
		return "", fmt.Errorf("%s has no identity after the @", arg)
	}
	name, query, err := splitStoreAddress(arg, "")
	if err != nil {
		return "", err
	}
	candidate, _, err := store.ResolveIdentity(name, query, nil)
	return candidate.Path, err
}

func runInspect(cmd *cobra.Command, args []string) error {
	overlayArg := args[0]

	overlayPath, err := inspectedFile(cmd.Context(), overlayArg)
	if err != nil && module.Normalize(overlayArg) == config.BaseRecipeName() {
		if base := config.FindBaseImage(); base != "" {
			overlayPath, err = base, nil
		}
	}
	if err != nil {
		return err
	}
	if err := utils.CheckFile(overlayPath); err != nil {
		return fmt.Errorf("%s %w", displayPath(overlayPath), err)
	}
	if !utils.IsOverlay(overlayPath) && !utils.IsSif(overlayPath) {
		return fmt.Errorf("%s: %w", displayPath(overlayPath), errNotOverlayFile)
	}

	verify, _ := cmd.Flags().GetBool("validate")
	if verify && !utils.IsSqf(overlayPath) {
		return fmt.Errorf("--validate reads a .sqf overlay, not %s", filepath.Ext(overlayPath))
	}
	if err := requireFormat(overlayPath); err != nil {
		return err
	}

	if inspectJSON {
		return runInspectJSON(cmd, overlayPath, verify)
	}

	if utils.IsImg(overlayPath) {
		return displayImgInfo(overlayPath)
	}
	if err := displayImageInfo(overlayPath); err != nil {
		return err
	}
	if verify {
		return verifyImage(cmd, overlayPath)
	}
	return nil
}

// verifyImage runs both checks and reports each, so a bad key does not hide a
// bad payload. Two checks that fail for one reason report it once.
func verifyImage(cmd *cobra.Command, overlayPath string) error {
	keysErr, payloadErr := verifyKeys(overlayPath), verifyPayload(cmd, overlayPath)
	if keysErr != nil && payloadErr != nil && keysErr.Error() == payloadErr.Error() {
		return keysErr
	}
	return errors.Join(keysErr, payloadErr)
}

// verifyKeys reports whether the identity and equivalence keys the manifest
// records regenerate from the sources embedded in the image.
func verifyKeys(overlayPath string) error {
	check, note, err := checkKeys(overlayPath)
	switch {
	case err != nil:
		return err
	case check == report.CheckOK:
		utils.PrintSuccess("%s", note)
	default:
		utils.PrintMessage("%s", note)
	}
	return nil
}

// checkKeys is the keys check: ok, not recorded, or failed with the reason as
// the error. The note says what a pass or a skip means.
func checkKeys(overlayPath string) (report.Check, string, error) {
	m, err := meta.ReadManifest(overlayPath)
	if err != nil {
		return report.CheckFailed, "", err
	}
	switch {
	case m.Keys.Identity.Empty():
		return report.CheckNotRecorded, "No keys recorded; there is nothing to regenerate.", nil
	case m.BuildType == meta.BuildTypeSnapshot:
		return report.CheckNotRecorded, "A snapshot's identity is its payload; the payload check covers it.", nil
	}
	artifact, err := compare.Read(overlayPath)
	if err != nil {
		return report.CheckFailed, "", err
	}
	if reason := artifact.Unusable(); reason != "" {
		return report.CheckFailed, "", fmt.Errorf("keys do not regenerate: %s", reason)
	}
	return report.CheckOK, "Keys regenerate from the embedded sources.", nil
}

// verifyPayload reads the overlay's files and reports whether they match the
// payload key its manifest records.
func verifyPayload(cmd *cobra.Command, overlayPath string) error {
	check, note, err := checkPayload(cmd.Context(), overlayPath)
	switch {
	case err != nil:
		return err
	case check == report.CheckOK:
		utils.PrintSuccess("%s", note)
	default:
		utils.PrintMessage("%s", note)
	}
	return nil
}

// checkPayload is the payload check: ok, not recorded, or failed with the
// reason as the error.
func checkPayload(ctx context.Context, overlayPath string) (report.Check, string, error) {
	err := freeze.VerifyPayload(ctx, overlayPath)
	switch {
	case err == nil:
		return report.CheckOK, "Payload matches the recorded key.", nil
	case errors.Is(err, freeze.ErrNoPayloadKey):
		return report.CheckNotRecorded, "All files can be read. No payload key is recorded to compare them with.", nil
	}
	return report.CheckFailed, "", err
}

// imageType reports the recipe type the image was built as — app, os, data or
// env — taken from its embedded metadata. An image built before that metadata
// has none, and its layout cannot tell app from data, so that reports "" for
// unknown.
func imageType(imagePath string) artifact.Type {
	if rt, err := meta.ReadRuntime(imagePath); err == nil {
		switch rt.Type {
		case artifact.TypeOS, artifact.TypeApp, artifact.TypeData, artifact.TypeEnv:
			return rt.Type
		}
	}
	return ""
}

// typeLabel is how a type is written for a reader. Only env differs from its
// stored value: it is spelled out so it cannot be read as the environment
// variables the rest of the tool calls env, and so a .sqf and the .img it came
// from say the same word.
func typeLabel(typ artifact.Type) string {
	switch typ {
	case artifact.TypeEnv:
		return "environment"
	case "":
		return "unknown"
	}
	return string(typ)
}

// displayPayload prints where the image's payload sits inside the container and
// what it deletes from the layers below.
//
// An environment shows no prefix of its own: every one of them records the same
// EnvPrefix, so printing it says nothing that the type has not already said.
func displayPayload(overlayPath string, typ artifact.Type, prefix string) {
	whiteouts, convention := 0, ""
	if typ == artifact.TypeEnv {
		if m, err := meta.ReadManifest(overlayPath); err == nil && m.Snapshot != nil {
			whiteouts, convention = m.Snapshot.Whiteouts, m.Snapshot.Convention
		}
	}
	showPrefix := prefix != "" && (typ == artifact.TypeApp || typ == artifact.TypeData)
	if !showPrefix && whiteouts == 0 {
		return
	}

	fmt.Println(utils.StyleTitle("Payload"))
	if showPrefix {
		fmt.Printf("  %-14s %s\n", "Prefix:", prefix)
	}
	if whiteouts > 0 {
		fmt.Printf("  %-14s %d (from %s markers)\n", "Deletions:", whiteouts, convention)
	}
}

// imagePrefix reports where the payload sits inside the container, or "" when the
// artifact does not say. Only the artifact is asked: a filename is an address,
// never a naming claim, and decoding one changes the answer when a file is
// renamed.
func imagePrefix(imagePath string) string {
	rt, err := meta.ReadRuntime(imagePath)
	if err != nil {
		return ""
	}
	return rt.Prefix
}

// normalizeTime parses ctime()-style timestamps produced by tune2fs and unsquashfs
// (both run with LC_ALL=C) and reformats them as "2006-01-02 15:04:05".
// Falls back to the original string if parsing fails.
func normalizeTime(s string) string {
	if t, ok := squashfs.ParseStatTime(s); ok {
		return t.Format("2006-01-02 15:04:05")
	}
	return s
}

// displayImageInfo prints rich info for an immutable image. A foreign
// SIF's payload starts partway into the file, so its archive reads take that
// offset; a .sqf is the same reads at 0.
func displayImageInfo(overlayPath string) error {
	fileInfo, err := os.Stat(overlayPath)
	if err != nil {
		return fmt.Errorf("failed to stat file: %w", err)
	}

	var offset int64
	if utils.IsSif(overlayPath) {
		part, err := sif.PrimarySystemPartition(overlayPath)
		if err != nil {
			return fmt.Errorf("not a readable SIF: %w", err)
		}
		offset = part.Offset
	}

	sqStats, unsquashfsErr := squashfs.GetSquashFSStatsAt(overlayPath, offset)
	typ := imageType(overlayPath)
	description, notes, varLines, diagnostics := readEnvFile(overlayPath)
	printDiagnostics(diagnostics)

	// File section
	fmt.Println(utils.StyleTitle("File"))
	fmt.Printf("  %-14s %s\n", "Name:", filepath.Base(overlayPath))
	displayDescription(description)
	fmt.Printf("  %-14s %s\n", "Path:", overlayPath)
	fmt.Printf("  %-14s %s\n", "Size:", units.FormatSize(fileInfo.Size()))
	fmt.Printf("  %-14s %s (Read-Only)\n", "Type:", typeLabel(typ))
	if typ == artifact.TypeOS {
		if osInfo := squashfs.GetOSInfoAt(overlayPath, offset); osInfo != nil {
			fmt.Printf("  %-14s %s\n", "Distro:", osInfo.String())
		}
	}
	if sqStats != nil && sqStats.CreatedTime != "" {
		fmt.Printf("  %-14s %s\n", "Created:", normalizeTime(sqStats.CreatedTime))
	} else {
		fmt.Printf("  %-14s %s\n", "Modified:", fileInfo.ModTime().Format("2006-01-02 15:04:05"))
	}

	// SquashFS section
	fmt.Println(utils.StyleTitle("SquashFS"))
	if unsquashfsErr == nil && sqStats != nil {
		comprStr := sqStats.Compression
		if sqStats.CompressionLevel > 0 {
			comprStr = fmt.Sprintf("%s (level %d)", sqStats.Compression, sqStats.CompressionLevel)
		}
		fmt.Printf("  %-14s %s\n", "Compression:", comprStr)
		fmt.Printf("  %-14s %s\n", "Block Size:", units.FormatSize(sqStats.BlockSize))
		fmt.Printf("  %-14s %d\n", "Inodes:", sqStats.NumInodes)
		fmt.Printf("  %-14s %d\n", "Fragments:", sqStats.NumFragments)
		if sqStats.DuplicatesRemoved {
			fmt.Printf("  %-14s %s\n", "Deduplication:", "enabled")
		}
	} else if errors.Is(unsquashfsErr, toolpath.ErrToolMissing) {
		fmt.Printf("  %-14s unsquashfs not available\n", "Details:")
	} else {
		fmt.Printf("  %-14s cannot be read; the file may be damaged\n", "Details:")
	}

	// Where the payload sits inside the container. Nothing is mounted there: the
	// whole image is mounted as one overlay layer, and this is the prefix its
	// contents appear under.
	prefix := imagePrefix(overlayPath)
	displayPayload(overlayPath, typ, prefix)

	// Conda environment section, read from under that same prefix. Without one
	// there is nowhere to look, and guessing would report another image's layout.
	if prefix != "" {
		displayCondaEnv(overlayPath, prefix)
	}

	// Environment variables section
	displayEnvVars(notes, varLines)

	// Identity addresses one exact build; equivalence says what may stand in for
	// it. Both are what `store` and a project lock resolve by.
	displayKeys(overlayPath)

	// Diagnostic provenance is off the mount path and optional for images built
	// before manifests recorded build tools.
	displayBuildTools(overlayPath)

	return nil
}

// displayKeys prints the artifact's identity and equivalence keys, and its payload key when it has one.
//   - The keys are regenerated from the image rather than read from the manifest, so what is shown is what `store` and `project` will resolve by.
//   - An image without readable metadata prints nothing, like the Build section.
func displayKeys(imagePath string) {
	artifact, err := compare.Read(imagePath)
	if err != nil {
		return
	}
	// FormatKeyRef, not Empty: a half-recorded key renders as "" and is not a key.
	identity, equiv := store.FormatKeyRef(artifact.IdentityRef()), store.FormatKeyRef(artifact.EquivRef())
	if identity == "" && equiv == "" {
		// An image that records keys its own files no longer reproduce is said so. One that records none has nothing to show.
		if m, err := meta.ReadManifest(imagePath); err == nil && !m.Keys.Identity.Empty() && artifact.Unusable() != "" {
			utils.PrintWarning("Keys cannot be regenerated:\n%s", artifact.Unusable())
		}
		return
	}

	fmt.Println(utils.StyleTitle("Keys"))
	if artifact.Name != "" {
		fmt.Printf("  %-14s %s\n", "Overlay:", artifact.Name)
	}
	if identity != "" {
		fmt.Printf("  %-14s %s\n", "Identity:", identity)
	}
	if equiv != "" {
		fmt.Printf("  %-14s %s\n", "Equivalence:", equiv)
	}
	if m, err := meta.ReadManifest(imagePath); err == nil && !m.Keys.Payload.Empty() {
		fmt.Printf("  %-14s %s\n", "Payload:", store.FormatKeyRef(m.Keys.Payload))
	}
}

func displayBuildTools(imagePath string) {
	m, err := meta.ReadManifest(imagePath)
	if err != nil || m.Build.Tools.Empty() {
		return
	}

	fmt.Println(utils.StyleTitle("Build"))
	tools := m.Build.Tools
	if !tools.Condatainer.Empty() {
		fmt.Printf("  %-14s %s\n", "Condatainer:", tools.Condatainer.Version)
	}
	if !tools.Apptainer.Empty() {
		value := tools.Apptainer.Version
		if tools.Apptainer.Name != "" && tools.Apptainer.Name != "apptainer" {
			name := tools.Apptainer.Name
			if name == "singularity" {
				name = "Singularity"
			}
			value = name + " " + value
		}
		fmt.Printf("  %-14s %s\n", "Apptainer:", value)
	}
	if !tools.Micromamba.Empty() {
		fmt.Printf("  %-14s %s\n", "Micromamba:", tools.Micromamba.Version)
	}
	if !tools.Mksquashfs.Empty() {
		fmt.Printf("  %-14s %s\n", "Mksquashfs:", tools.Mksquashfs.Version)
	}
	if !tools.Fuse2fs.Empty() {
		fmt.Printf("  %-14s %s\n", "Fuse2fs:", tools.Fuse2fs.Version)
	}
	if !tools.FuseOverlayfs.Empty() {
		fmt.Printf("  %-14s %s\n", "FuseOverlayfs:", tools.FuseOverlayfs.Version)
	}
}

// displayImgInfo prints rich info for an ext3 overlay image,
// identical to what `condatainer overlay inspect` shows.
func displayImgInfo(overlayPath string) error {
	stats, err := ext3.GetStats(overlayPath)
	if err != nil {
		return err
	}

	usedBytes, diskPct := stats.Usage()
	totalBytes := stats.TotalBlocks * stats.BlockSize
	reservedBytes := stats.ReservedBlocks * stats.BlockSize
	freeBytes := stats.FreeBlocks*stats.BlockSize - reservedBytes
	usedInodes := stats.TotalInodes - stats.FreeInodes
	inodePct := stats.InodeUsage()
	fileInfo, statErr := os.Stat(overlayPath)
	description, notes, varLines, diagnostics := readEnvFile(overlayPath)
	printDiagnostics(diagnostics)

	// File section
	fmt.Println(utils.StyleTitle("File"))
	fmt.Printf("  %-14s %s\n", "Name:", filepath.Base(overlayPath))
	displayDescription(description)
	fmt.Printf("  %-14s %s\n", "Path:", overlayPath)
	fmt.Printf("  %-14s %s\n", "Size:", units.FormatSize(stats.FileSizeBytes))
	// Not a recipe type: an .img is a mutable working overlay, never built from a
	// recipe, so it carries no embedded metadata to take a type from.
	if stats.IsSparse {
		fmt.Printf("  %-14s %s (Writable; %s on disk)\n", "Type:", "environment", units.FormatSize(stats.FileBlocksUsed))
	} else {
		fmt.Printf("  %-14s %s (Writable)\n", "Type:", "environment")
	}
	// Filesystem section
	fmt.Println(utils.StyleTitle("Filesystem"))
	fmt.Printf("  %-14s %s\n", "Format:", stats.FilesystemType)
	fmt.Printf("  %-14s %s\n", "State:", stats.FilesystemState)
	fmt.Printf("  %-14s %d bytes\n", "Block Size:", stats.BlockSize)
	// fmt.Printf("  %-14s %s\n", "UUID:", stats.FilesystemUUID)
	fmt.Printf("  %-14s %s\n", "Created:", normalizeTime(stats.CreatedTime))
	if statErr == nil {
		fmt.Printf("  %-14s %s\n", "Modified:", fileInfo.ModTime().Format("2006-01-02 15:04:05"))
	}
	if stats.LastMounted != "" && stats.LastMounted != "<not available>" {
		fmt.Printf("  %-14s %s\n", "Last Mounted:", normalizeTime(stats.LastMounted))
	}

	// Ownership section
	fmt.Println(utils.StyleTitle("Ownership"))
	if stats.UpperUID == 0 && stats.UpperGID == 0 {
		fmt.Printf("  %-14s %s (use with --fakeroot)\n", "Inner Owner:", "root")
	} else if stats.UpperUID >= 0 {
		fmt.Printf("  %-14s UID=%d GID=%d\n", "Inner Owner:", stats.UpperUID, stats.UpperGID)
	} else {
		fmt.Printf("  %-14s unknown\n", "Inner Owner:")
	}

	// Disk Usage section
	fmt.Println(utils.StyleTitle("Disk Usage"))
	fmt.Printf("  %-14s %s / %s (%.2f%%)\n", "Used:",
		units.FormatSize(usedBytes),
		units.FormatSize(totalBytes),
		diskPct)
	if stats.ReservedBlocks > 0 {
		reservedPct := float64(stats.ReservedBlocks) / float64(stats.TotalBlocks) * 100
		fmt.Printf("  %-14s %s (%.1f%% for root)\n", "Reserved:", units.FormatSize(reservedBytes), reservedPct)
	}
	fmt.Printf("  %-14s %s\n", "Free:", units.FormatSize(freeBytes))

	// Inode Usage section
	fmt.Println(utils.StyleTitle("Inode Usage"))
	fmt.Printf("  %-14s %d / %d (%.2f%%)\n", "Used:",
		usedInodes,
		stats.TotalInodes,
		inodePct)
	fmt.Printf("  %-14s %d\n", "Free:", stats.FreeInodes)

	// Where a writable overlay's conda prefix sits. Nothing is mounted there —
	// the image is attached as one overlay layer — and the value is fixed rather
	// than read, because an .img carries no manifest to read it from.
	fmt.Println(utils.StyleTitle("Payload"))
	fmt.Printf("  %-14s %s\n", "Prefix:", meta.EnvPrefix)

	// Conda environment section, under that same prefix
	displayCondaEnv(overlayPath, meta.EnvPrefix)

	// Environment variables section
	displayEnvVars(notes, varLines)

	return nil
}

// readEnvFile resolves an image's description, notes, var lines, and non-fatal diagnostics from its runtime metadata, with {prefix} resolved to the install prefix.
//   - A writable .img reads its .env sidecar instead, merged with a paired snapshot's own variables when one is autoloaded.
//   - Var lines are sorted KEY=VALUE.
//   - Called once per `inspect` run — its caller prints the diagnostics once, rather than once per section that wants a piece of this.
func readEnvFile(overlayPath string) (description string, notes map[string]string, varLines []string, diagnostics []container.Diagnostic) {
	description, configs, notes, diagnostics := container.ResolveOverlayEnv(overlayPath)
	keys := make([]string, 0, len(configs))
	for k := range configs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		varLines = append(varLines, k+"="+configs[k])
	}
	return description, notes, varLines, diagnostics
}

// printDiagnostics prints non-fatal container-setup messages the way
// cmd/internal/ui.RenderExecPlan does for exec/run.
func printDiagnostics(diagnostics []container.Diagnostic) {
	for _, d := range diagnostics {
		switch d.Level {
		case "warn", "warning":
			utils.PrintWarning("%s", d.Message)
		case "note":
			utils.PrintNote("%s", d.Message)
		case "error":
			utils.PrintError("%s", d.Message)
		default:
			utils.PrintMessage("%s", d.Message)
		}
	}
}

// displayDescription prints the Description line in the File section.
func displayDescription(description string) {
	if description != "" {
		fmt.Printf("  %-14s %s\n", "Description:", description)
	}
}

// displayCondaEnv reads conda-meta/history from inside the overlay and prints a
// "Conda Env" section with the channels and explicitly installed packages. It does
// nothing if the history is absent or unreadable. container.PairedInfo reads a .img
// and its autoloaded snapshot as one log, since the .img alone would look nearly empty.
func displayCondaEnv(overlayPath, envPrefix string) {
	info := container.PairedInfo(overlayPath, envPrefix)
	if info == nil {
		return
	}

	fmt.Println(utils.StyleTitle("Conda Env"))
	if len(info.Channels) > 0 {
		printWrapped("Channels:", strings.Join(info.Channels, " "), 4)
	}
	printWrapped("Packages:", strings.Join(info.Specs, " "), 4)
}

// printWrapped prints label + content (comma-separated tokens) wrapping at word
// boundaries to fit the terminal width, across at most maxLines lines.
// Any tokens that don't fit are summarised as "... and N more".
func printWrapped(label, content string, maxLines int) {
	prefix := "  " + label + " "
	indent := "    "
	tw := terminalWidth()
	if tw <= 0 {
		fmt.Printf("%s%s\n", prefix, strings.Join(strings.Fields(content), "   "))
		return
	}
	availFirst := max(tw-len(prefix), 20)
	availRest := max(tw-len(indent), 20)

	tokens := strings.Fields(content)
	var lines []string
	var cur strings.Builder
	remaining := 0

	for _, tok := range tokens {
		if maxLines > 0 && len(lines) >= maxLines {
			remaining++
			continue
		}
		avail := availRest
		if len(lines) == 0 {
			avail = availFirst
		}
		sep := ""
		if cur.Len() > 0 {
			sep = "   "
		}
		if cur.Len()+len(sep)+len(tok) <= avail {
			cur.WriteString(sep)
			cur.WriteString(tok)
		} else {
			if cur.Len() > 0 {
				lines = append(lines, cur.String())
				cur.Reset()
			}
			if maxLines > 0 && len(lines) >= maxLines {
				remaining++
				continue
			}
			cur.WriteString(tok)
		}
	}
	if cur.Len() > 0 {
		lines = append(lines, cur.String())
	}

	// If there are remaining tokens, ensure the suffix fits on the last line.
	// Bleed tokens back from the last line into remaining until it fits.
	if remaining > 0 && len(lines) > 0 {
		suffixAvail := availRest
		if len(lines) == 1 {
			suffixAvail = availFirst
		}
		for {
			suffix := fmt.Sprintf(" ... and %d more", remaining)
			last := lines[len(lines)-1]
			if len(last)+len(suffix) <= suffixAvail {
				break
			}
			idx := strings.LastIndex(last, "   ")
			if idx < 0 {
				break // single token on last line; let it overflow
			}
			lines[len(lines)-1] = last[:idx]
			remaining++
		}
	}

	for i, line := range lines {
		suffix := ""
		if i == len(lines)-1 && remaining > 0 {
			suffix = fmt.Sprintf(" ... and %d more", remaining)
		}
		if i == 0 {
			fmt.Printf("%s%s%s\n", prefix, line, suffix)
		} else {
			fmt.Printf("%s%s%s\n", indent, line, suffix)
		}
	}
}

// displayEnvVars prints the Environment section (env vars only) from the .env sidecar.
func displayEnvVars(notes map[string]string, varLines []string) {
	if len(varLines) == 0 {
		return
	}
	fmt.Println(utils.StyleTitle("Environment"))
	for _, line := range varLines {
		fmt.Printf("  - %s\n", line)
		varName, _, _ := strings.Cut(line, "=")
		if note, ok := notes[varName]; ok {
			fmt.Printf("    %s\n", ("# " + note))
		}
	}
}

// runInspectJSON prints the inspection document of one overlay file. With
// validate, the checks run after it is built, and a failed one fails the
// command once the document is printed.
func runInspectJSON(cmd *cobra.Command, overlayPath string, validate bool) error {
	doc := &report.Inspection{}
	describe := describeSquashFS
	if utils.IsImg(overlayPath) {
		describe = describeExt3
	}
	if err := describe(overlayPath, doc); err != nil {
		return err
	}

	var failed error
	if validate {
		doc.Checks = &report.Checks{}
		var keysErr, payloadErr error
		doc.Checks.Keys, _, keysErr = checkKeys(overlayPath)
		doc.Checks.Payload, _, payloadErr = checkPayload(cmd.Context(), overlayPath)
		for _, e := range []error{keysErr, payloadErr} {
			if e != nil {
				doc.Checks.Errors = append(doc.Checks.Errors, e.Error())
			}
		}
		failed = errors.Join(keysErr, payloadErr)
	}
	if err := report.Write(cmd.OutOrStdout(), doc); err != nil {
		return err
	}
	return failed
}

// describeSquashFS fills doc for a .sqf or .sif. What cannot be read is left
// out and named in the problems.
func describeSquashFS(path string, doc *report.Inspection) error {
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("failed to stat file: %w", err)
	}
	var offset int64
	if utils.IsSif(path) {
		part, err := sif.PrimarySystemPartition(path)
		if err != nil {
			return fmt.Errorf("not a readable SIF: %w", err)
		}
		offset = part.Offset
	}
	rec := &doc.Overlay
	rec.Location = plannedLocation(path, true)
	problem := func(format string, a ...any) {
		doc.Problems = append(doc.Problems, report.Problem{Message: fmt.Sprintf(format, a...)})
	}

	rt, err := meta.ReadRuntime(path)
	if err == nil {
		rec.Name, rec.Type, rec.Arch, rec.Runtime = rt.Name, rt.Type, rt.Platform.Arch, &rt
	} else if !errors.Is(err, meta.ErrNoRuntime) {
		problem("cannot read the runtime: %v", err)
	}
	if m, err := meta.ReadManifest(path); err == nil {
		rec.Manifest = &m
		if !m.Keys.Identity.Empty() || !m.Keys.Equiv.Empty() || !m.Keys.Payload.Empty() {
			rec.Keys = &m.Keys
		}
	} else if !errors.Is(err, meta.ErrNoManifest) {
		problem("cannot read the manifest: %v", err)
	}

	if st, err := squashfs.GetSquashFSStatsAt(path, offset); err == nil {
		rec.SquashFS = &report.SquashFS{
			Compression: st.Compression, CompressionLevel: st.CompressionLevel, BlockSize: st.BlockSize,
			Inodes: st.NumInodes, Fragments: st.NumFragments, DuplicatesRemoved: st.DuplicatesRemoved,
			Created: isoTime(st.CreatedTime),
		}
	} else {
		problem("cannot read the SquashFS details: %v", err)
	}
	if rec.Type == artifact.TypeOS {
		if osInfo := squashfs.GetOSInfoAt(path, offset); osInfo != nil {
			rec.Distro = osInfo.String()
		}
	}

	if utils.IsSqf(path) {
		if data := image.ReadFile(path, meta.RecipePath); data != nil {
			rec.Recipe = string(data)
		}
		if rt.Prefix != "" {
			rec.Conda = condaOf(container.PairedInfo(path, rt.Prefix))
		}
		if rec.Type == artifact.TypeEnv {
			rec.OtherFiles = otherFiles(path, doc)
		}
	}
	return nil
}

// describeExt3 fills doc for a writable .img, which has no manifest or runtime.
func describeExt3(path string, doc *report.Inspection) error {
	stats, err := ext3.GetStats(path)
	if err != nil {
		return err
	}
	rec := &doc.Overlay
	rec.Location = plannedLocation(path, true)
	rec.Type = artifact.TypeEnv
	rec.Size = stats.FileSizeBytes
	if stats.IsSparse {
		rec.SizeOnDisk = stats.FileBlocksUsed
	}

	fs := &report.Filesystem{Format: stats.FilesystemType, State: stats.FilesystemState, BlockSize: stats.BlockSize,
		Created: isoTime(stats.CreatedTime)}
	if info, err := os.Stat(path); err == nil {
		fs.Modified = info.ModTime().Format(time.RFC3339)
	}
	if stats.LastMounted != "" && stats.LastMounted != "<not available>" {
		fs.LastMounted = isoTime(stats.LastMounted)
	}
	rec.Filesystem = fs

	switch {
	case stats.UpperUID == 0 && stats.UpperGID == 0:
		rec.Owner = &report.Owner{Fakeroot: true}
	case stats.UpperUID >= 0:
		rec.Owner = &report.Owner{UID: &stats.UpperUID, GID: &stats.UpperGID}
	}
	used, _ := stats.Usage()
	rec.Usage = &report.Usage{Used: used, Total: stats.TotalBlocks * stats.BlockSize,
		InodesUsed: stats.TotalInodes - stats.FreeInodes, InodesTotal: stats.TotalInodes}

	rec.Conda = condaOf(container.PairedInfo(path, meta.EnvPrefix))
	rec.OtherFiles = otherFiles(path, doc)
	return nil
}

// condaOf is the Conda block for an image's history, nil when it has none.
func condaOf(info *conda.CondaInfo) *report.Conda {
	if info == nil {
		return nil
	}
	packages := info.Specs
	if packages == nil {
		packages = []string{}
	}
	return &report.Conda{Channels: info.Channels, Packages: packages}
}

// otherFiles reports whether the payload holds an entry other than /cnt_env,
// not counting a .sqf's own metadata directory. It is nil, with a problem,
// when the image cannot be listed.
func otherFiles(path string, doc *report.Inspection) *bool {
	names, err := image.TopLevel(path)
	if err != nil {
		doc.Problems = append(doc.Problems, report.Problem{Message: fmt.Sprintf("cannot list the payload: %v", err)})
		return nil
	}
	other := len(entriesOutsideEnv(names)) > 0
	return &other
}

// entriesOutsideEnv are the names at a payload's root that are not the Conda
// environment, leaving out a .sqf's own metadata directory.
func entriesOutsideEnv(names []string) []string {
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool {
		return name == "cnt_env" || name == meta.DirName
	})
}

// isoTime writes a time the tools print as ctime() text in RFC 3339, and
// keeps the text when it does not parse. The tools print local time, so the
// clock reading is taken in the local zone.
func isoTime(s string) string {
	if t, ok := squashfs.ParseStatTime(s); ok {
		local := time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.Local)
		return local.Format(time.RFC3339)
	}
	return s
}
