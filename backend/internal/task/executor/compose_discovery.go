package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"xirang/backend/internal/backupasset/recoverylaunch"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/logger"
	"xirang/backend/internal/model"
	"xirang/backend/internal/sshutil"
)

type ComposeDiscovery struct {
	pgSources           map[string]composePGSource
	sealBytes           int64
	Projects            int      `json:"projects"`
	Services            int      `json:"services"`
	NamedVolumes        int      `json:"named_volumes"`
	Images              int      `json:"images"`
	Ready               bool     `json:"ready"`
	ImageBytes          *int64   `json:"image_bytes,omitempty"`
	ImageBytesScope     string   `json:"image_bytes_scope,omitempty"`
	ImageStatus         string   `json:"image_status"`
	ConfigFiles         int      `json:"config_files"`
	SecretFiles         int      `json:"secret_files"`
	EncryptionAvailable bool     `json:"encryption_available"`
	ConfigStatus        string   `json:"config_status"`
	Missing             []string `json:"missing"`
	serviceIDs          map[string]string
	PauseCandidates     []ComposePauseCandidate `json:"pause_candidates,omitempty"`
	pauseIDs            map[string]string
	WriterIDs           []string `json:"-"`
	ConfigPaths         []string `json:"-"`
	configs             map[string][32]byte
	projects            map[string]composeProject
}

type composeProject struct {
	BridgeProofs     map[string]string `json:"-"`
	pgBindComponents []string
	PGDataBindPaths  []string `json:"-"`
	Project          string
	RetiredPGVolumes map[string]bool `json:"-"`
	ImportedPG       []string        `json:"-"`
	Images           map[string]recoverylaunch.ImageCopy
	Sizes            map[string]int64
	Failure          string
	Volumes          map[string]string
	Containers       map[string]composeContainer
}

type composeContainer struct {
	BridgeID       string
	Published      []recoverylaunch.PortBinding
	Name, PGData   string
	PGDataVerified bool
	Exclusive      bool
	Writable       map[string]bool
	ID, Image      string
	Running        bool
	Mounts         map[string]string
}

var errComposeSource = errors.New("compose source unavailable or incomplete")

// Arguments are data. Never source a project file or execute recovered commands.
func composeNodeCommand(ctx context.Context, node model.Node, out io.Writer, args ...string) error {
	return composeNodeInput(ctx, node, out, nil, args...)
}

func composeNodeInput(ctx context.Context, node model.Node, out io.Writer, input []byte, args ...string) (resultErr error) {
	if strings.TrimSpace(node.Host) == "" {
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		cmd.Stdout = out
		if input != nil {
			cmd.Stdin = bytes.NewReader(input)
		}
		cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=/"}
		if cmd.Run() != nil {
			return errComposeSource
		}
		return nil
	}
	client, err := DialSSHForNodePurpose(ctx, node, sshutil.PurposeTaskBackup)
	if err != nil {
		return errComposeSource
	}
	defer func() {
		if err := client.Close(); err != nil && resultErr == nil {
			logger.Module("executor").Debug().Msg("Compose 命令完成后关闭 SSH 连接失败")
		}
	}()
	var command strings.Builder
	command.WriteString("exec ")
	if NeedsSudo(node) {
		command.WriteString("sudo -n -- ")
	}
	for _, arg := range args {
		command.WriteString(ShellEscape(arg))
		command.WriteByte(' ')
	}
	request := sshutil.RawCommandSpec{Command: command.String()}
	if input != nil {
		request.SecretStdin = &sshutil.SecretStdin{Value: input}
	}
	stream, err := sshutil.NewSSHCommandRunnerWithJoinedTransportClose(client, 1).OpenRawExecution(ctx, request)
	if err != nil {
		return errComposeSource
	}
	_, copyErr := io.Copy(out, stream)
	if copyErr != nil {
		_ = stream.Cancel()
	}
	done, joinErr := stream.Join()
	if copyErr != nil || joinErr != nil || !done.ExitCodeKnown || done.ExitCode != 0 {
		return errComposeSource
	}
	return nil
}

type composeBuffer struct {
	bytes.Buffer
	limit int
}

func (b *composeBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.Len() {
		return 0, errComposeSource
	}
	return b.Buffer.Write(p)
}
func (b *composeBuffer) ReadFrom(r io.Reader) (int64, error) {
	return io.Copy(struct{ io.Writer }{b}, r)
}
func composeQuery(ctx context.Context, node model.Node, program string, args ...string) ([]byte, error) {
	buf := &composeBuffer{limit: 16 << 20}
	err := composeNodeCommand(ctx, node, buf, append([]string{"python3", "-I", "-c", program}, args...)...)
	return buf.Bytes(), err
}

const composeInventoryScript = `import os,sys,json,stat
root=sys.argv[1]
if os.path.realpath(root)!=root: raise ValueError()
if not stat.S_ISDIR(os.stat(root).st_mode): print('[]');sys.exit()
items=[]
flags=os.O_RDONLY|os.O_DIRECTORY|os.O_NOFOLLOW
def walk(fd,base):
 names=os.listdir(fd)
 if base and 'PG_VERSION' in names and 'base' in names and 'global' in names:return
 for n in names:
  m=os.stat(n,dir_fd=fd,follow_symlinks=False).st_mode
  kind='directory' if stat.S_ISDIR(m) else 'file' if stat.S_ISREG(m) else 'symlink'
  entry=dict(Path=os.path.join(base,n),Type=kind);items.append(entry)
  if len(items)>100000:raise ValueError()
  if kind=='directory':
   try: child=os.open(n,flags,dir_fd=fd)
   except PermissionError:entry['Type']='unreadable';continue
   try: walk(child,entry['Path'])
   finally:os.close(child)
walk(os.open(root,flags),'')
print(json.dumps(items))`
const composeReadScript = `import os,sys,stat
fd=os.open(sys.argv[1],os.O_DIRECTORY|os.O_NOFOLLOW)
for component in sys.argv[2].split('/'):
 if component in ('','.','..'):raise ValueError()
 child=os.open(component,os.O_RDONLY|os.O_NOFOLLOW|os.O_NONBLOCK,dir_fd=fd);os.close(fd);fd=child
if not stat.S_ISREG(os.fstat(fd).st_mode):raise ValueError()
sys.stdout.buffer.write(os.fdopen(fd,'rb').read(1048577))`

func composeInventory(ctx context.Context, node model.Node, root string) ([]recoverylaunch.Entry, error) {
	return inspectComposeInventory(ctx, node, root, nil)
}

// PG owns its 0700 data directory. Only the discovery pass may postpone a
// permission error until it proves that this exact directory is retired.
func inspectComposeInventory(ctx context.Context, node model.Node, root string, denied map[string]bool) ([]recoverylaunch.Entry, error) {
	var items []recoverylaunch.Entry
	if strings.TrimSpace(node.Host) != "" {
		raw, err := composeQuery(ctx, node, composeInventoryScript, root)
		if err != nil || json.Unmarshal(raw, &items) != nil {
			return nil, errComposeSource
		}
		for i, item := range items {
			if item.Type == "unreadable" {
				if denied == nil {
					return nil, errComposeSource
				}
				denied[item.Path] = true
				items[i].Type = recoverylaunch.Directory
			}
		}
		return items, nil
	}
	err := filepath.WalkDir(root, func(name string, d fs.DirEntry, err error) error {
		if denied != nil && name != root && d != nil && d.IsDir() && errors.Is(err, fs.ErrPermission) {
			denied[strings.TrimPrefix(name, root+"/")] = true
			return filepath.SkipDir
		}
		if err != nil || len(items) >= 100000 || ctx.Err() != nil {
			return errComposeSource
		}
		if name == root {
			return nil
		}
		kind := recoverylaunch.Symlink
		if d.IsDir() {
			kind = recoverylaunch.Directory
		} else if d.Type().IsRegular() {
			kind = recoverylaunch.RegularFile
		}
		items = append(items, recoverylaunch.Entry{Path: strings.TrimPrefix(name, root+"/"), Type: kind})
		if d.IsDir() {
			if _, err := os.Lstat(filepath.Join(name, "PG_VERSION")); err == nil {
				if _, err := os.Lstat(filepath.Join(name, "global", "pg_control")); err == nil {
					return filepath.SkipDir
				}
			}
		}
		return nil
	})
	return items, err
}

// Read-only handles carry no pending writes. A cleanup failure must not
// overwrite the result of the capture or expose a source path in the log.
func closeComposeInput(input io.Closer) {
	if err := input.Close(); err != nil {
		logger.Module("executor").Warn().Msg("关闭组合备份读取句柄失败")
	}
}

func readComposeSource(ctx context.Context, node model.Node, root, name string) ([]byte, error) {
	if strings.TrimSpace(node.Host) != "" {
		return composeQuery(ctx, node, composeReadScript, root, name)
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, errComposeSource
	}
	defer closeComposeInput(dir)
	info, err := dir.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errComposeSource
	}
	f, err := dir.Open(name)
	if err != nil {
		return nil, errComposeSource
	}
	defer closeComposeInput(f)
	return io.ReadAll(io.LimitReader(f, 1<<20+1))
}

func DiscoverCompose(ctx context.Context, node model.Node, source string) (*ComposeDiscovery, error) {
	return discoverCompose(ctx, node, source, "")
}

func discoverCompose(ctx context.Context, node model.Node, source, output string) (*ComposeDiscovery, error) {
	root := path.Clean(source)
	if !path.IsAbs(root) || root == "/" {
		return nil, errComposeSource
	}
	denied := map[string]bool{}
	items, err := inspectComposeInventory(ctx, node, root, denied)
	if err != nil {
		return nil, errComposeSource
	}
	app := &ComposeDiscovery{projects: map[string]composeProject{}, configs: map[string][32]byte{}, serviceIDs: map[string]string{}, Missing: []string{}, ImageStatus: "unknown", ConfigStatus: "unknown"}
	if evidence, ok := RecoverySourceEvidenceFromContext(ctx); ok {
		if len(denied) != 0 {
			return app.block("mount")
		}
		return discoverDelivered(ctx, node, root, items, evidence, app)
	}
	reserved := map[string]bool{}
	for _, item := range items {
		switch path.Base(item.Path) {
		case ".xirang-images", ".xirang-volumes":
			reserved[path.Dir(item.Path)] = true
		}
	}
	for _, item := range items {
		if !recoverylaunch.IsManifest(item.Path) {
			continue
		}
		dir := path.Dir(item.Path)
		if dir == "." {
			dir = ""
		}
		app.Projects++
		if app.Projects > 128 {
			return app.block("project")
		}
		if reserved[path.Dir(item.Path)] {
			app.addMissing("project")
			continue
		}
		project, err := inspectComposeProject(ctx, node, path.Join(root, dir), path.Base(item.Path))
		if err != nil {
			switch project.Failure {
			case "image":
				app.ImageStatus = "download_required"
				app.addMissing("image")
			case "architecture", "mount":
				app.addMissing(project.Failure)
			default:
				app.addMissing("project")
			}
			continue
		}
		app.projects[dir] = project
		if len(project.Volumes) > 0 {
			items = append(items, recoverylaunch.Entry{Path: path.Join(dir, ".xirang-volumes"), Type: recoverylaunch.Directory})
		}
		for volume := range project.Volumes {
			items = append(items, recoverylaunch.Entry{Path: path.Join(dir, ".xirang-volumes", volume), Type: recoverylaunch.Directory})
		}
	}
	if app.Projects == 0 {
		if len(denied) != 0 {
			return nil, errComposeSource
		}
		return nil, nil
	}
	app.EncryptionAvailable = composeEncryptionAvailable()
	if !app.EncryptionAvailable {
		app.addMissing("encryption")
		app.ConfigStatus = "unavailable"
	}
	app.measureImages()
	read := func(name string) ([]byte, error) {
		data, err := readComposeSource(ctx, node, root, name)
		if err != nil {
			return nil, errComposeSource
		}
		app.configs[name] = sha256.Sum256(data)
		return data, nil
	}
	result, spec, err := recoverylaunch.CompileProjects(items, read)
	for name := range app.configs {
		app.ConfigPaths = append(app.ConfigPaths, name)
		if !recoverylaunch.IsManifest(name) {
			app.SecretFiles++
		}
	}
	app.ConfigFiles = len(app.ConfigPaths)
	sort.Strings(app.ConfigPaths)
	if err != nil || result.Status != recoverylaunch.Supported {
		if result.Missing == "mount" && len(app.projects) != app.Projects {
			return app, errComposeSource
		}
		if result.Missing == "" {
			return app.block("config")
		}
		return app.block(result.Missing)
	}
	if app.EncryptionAvailable {
		app.ConfigStatus = "seal_planned"
	}
	if len(app.projects) != app.Projects {
		return app, errComposeSource
	}
	for _, s := range spec.Services {
		p := app.projects[s.ProjectDir]
		container, ok := p.Containers[s.SourceName]
		image, has := p.Images[s.Image]
		if !ok {
			return app.block("dependency")
		}
		if !has || container.Image != s.Image {
			app.ImageStatus = "unknown"
			return app.block("image")
		}
		if s.Platform != "" && strings.TrimSuffix(s.Platform, "/v8") != image.Platform {
			app.ImageStatus = "unknown"
			return app.block("architecture")
		}
		for _, m := range s.Mounts {
			if rw, exists := container.Writable[m.Target]; !exists || rw == m.ReadOnly {
				return app.block("mount")
			}
			local := strings.TrimPrefix(m.Source, s.ProjectDir+"/")
			if key, found := strings.CutPrefix(local, ".xirang-volumes/"); found {
				if p.Volumes[key] == "" || container.Mounts[m.Target] != key {
					return app.block("mount")
				}
			} else if container.Mounts[m.Target] != path.Join(root, s.ProjectDir, local) {
				return app.block("mount")
			}
		}
		if len(container.Mounts) != len(s.Mounts) {
			return app.block("mount")
		}
		if container.Running && len(s.Ports) > 0 && !recoverylaunch.IsPostgres(s.Image) && composeFullID.MatchString(container.BridgeID) && samePublishedPorts(s.Ports, container.Published) {
			p.recordBridge(s, image.ID)
			app.projects[s.ProjectDir] = p
		}
		if recoverylaunch.IsPostgres(s.Image) {
			before := len(p.Volumes)
			if output == "" || !retirePhysicalMount(&p, s, container, root, s.ProjectDir) {
				return app.block("mount")
			}
			app.projects[s.ProjectDir] = p
			app.NamedVolumes -= before - len(p.Volumes)
		}
		if container.Running {
			app.serviceIDs[s.Name] = container.ID
		}
	}
	for dir, p := range app.projects {
		for _, rel := range p.pgBindComponents {
			delete(denied, path.Join(dir, rel))
		}
	}
	if len(denied) != 0 {
		return app.block("mount")
	}
	if !matchesComposeEnvironment(ctx, node, app, spec, false) {
		return app.block("config")
	}
	if output != "" && app.EncryptionAvailable {
		if err := app.measureSealedScope(ctx, node, backupsource.Source{Path: root, Output: output}, items); err != nil {
			app.ConfigStatus = "unavailable"
			return app.block("config")
		}
	}
	if app.Services != len(spec.Services) {
		return app.block("dependency")
	}
	if len(app.Missing) > 0 {
		return app, errComposeSource
	}
	app.Ready = true
	app.offerPauseTargets(node.ID, root, spec)
	return app, nil
}
