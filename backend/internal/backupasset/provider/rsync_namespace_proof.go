package provider

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"xirang/backend/internal/backupasset"
	"xirang/backend/internal/backupsource"
	"xirang/backend/internal/rsyncconfinement"
)

// RsyncTreeNamespaceProof is supplied only by the trusted task executor.
// Remote observations are checked by the sender before and after rsync.
type RsyncTreeNamespaceProof struct {
	Nonce                 string
	ForbiddenFilesystemID uint64
	Expected              *RsyncTreeSenderIdentity
	MaxEntries            int64
	Filter                func(io.Writer) io.Writer
}

type RsyncTreeSenderIdentity struct {
	Device   uint64                          `json:"device"`
	Inode    uint64                          `json:"inode"`
	Operands []backupsource.NamespaceOperand `json:"operands"`
}

const guardedRsyncSenderPython = `import base64,json,os,signal,stat,subprocess,sys
nonce,source,blocked,expected,max_entries=sys.argv[1:6]
blocked=int(blocked)
max_entries=int(max_entries)
def observe():
    if not os.path.isabs(source) or len(source.encode('utf-8'))>4096 or any(c in source for c in '\x00\r\n'):
        raise ValueError('source')
    st=os.lstat(source)
    if stat.S_ISLNK(st.st_mode) or not stat.S_ISDIR(st.st_mode):
        raise ValueError('source')
    root=os.path.realpath(source)
    ids=set()
    count=0
    pending=[root]
    while pending:
        p=pending.pop()
        fsid=os.statvfs(p).f_fsid
        if fsid<=0 or fsid>0xffffffffffffffff or fsid==blocked:
            raise ValueError('filesystem')
        ids.add(fsid)
        if len(ids)>4096: raise ValueError('filesystems')
        if os.path.isdir(p):
            with os.scandir(p) as entries:
                for entry in entries:
                    count+=1
                    if count>max_entries: raise ValueError('entries')
                    s=entry.stat(follow_symlinks=False)
                    if not stat.S_ISLNK(s.st_mode): pending.append(entry.path)
    return {'device':st.st_dev,'inode':st.st_ino,'operands':[{'kind':'files','path':root,'filesystem_ids':sorted(ids)}]}
try:
    before=observe()
    if expected and before!=json.loads(base64.b64decode(expected,validate=True)):
        raise ValueError('identity')
except Exception:
    sys.exit(73)
child=subprocess.Popen(sys.argv[6:])
def forward(sig,frame):
    try: child.send_signal(sig)
    except ProcessLookupError: pass
signal.signal(signal.SIGTERM,forward)
signal.signal(signal.SIGHUP,forward)
status=child.wait()
try:
    after=observe()
    if status!=0 or before!=after: raise ValueError('identity')
    data=json.dumps(before,separators=(',',':'),ensure_ascii=True).encode('ascii')
    if len(data)>1048576: raise ValueError('size')
    sys.stderr.write('\nXIRANG-MANAGED-NAMESPACE-1 '+nonce+' '+base64.b64encode(data).decode('ascii')+'\n')
    sys.stderr.flush()
except Exception:
    if status==0: status=73
sys.exit(status if status>=0 else 128-status)
`

// BuildRsyncTreeGuardedSender constructs a closed sender wrapper; no caller
// supplied shell fragments or rsync options are accepted.
func BuildRsyncTreeGuardedSender(source, nonce string, forbidden uint64, expected *RsyncTreeSenderIdentity, sudo bool, maxEntries int64) (string, error) {
	decoded, err := hex.DecodeString(nonce)
	if err != nil || len(decoded) != 32 || strings.ToLower(nonce) != nonce || forbidden == 0 || maxEntries <= 0 {
		return "", fmt.Errorf("%w: invalid managed sender proof", backupasset.ErrInvalidState)
	}
	source, err = normalizedRsyncTreeDirectory(source, true)
	if err != nil {
		return "", err
	}
	encoded := ""
	if expected != nil {
		evidence := backupsource.NamespaceEvidence{Operands: expected.Operands}
		if expected.Inode == 0 || len(expected.Operands) != 1 || expected.Operands[0].Kind != backupsource.KindFiles || !evidence.Valid() {
			return "", fmt.Errorf("%w: invalid managed sender identity", backupasset.ErrInvalidState)
		}
		body, err := json.Marshal(expected)
		if err != nil {
			return "", err
		}
		encoded = base64.StdEncoding.EncodeToString(body)
	}
	command := "python3 -c " + rsyncTreeShellQuote(guardedRsyncSenderPython) + " " + rsyncTreeShellQuote(nonce) + " " + rsyncTreeShellQuote(source) + " " + rsyncTreeShellQuote(strconv.FormatUint(forbidden, 10)) + " " + rsyncTreeShellQuote(encoded) + " " + rsyncTreeShellQuote(strconv.FormatInt(maxEntries, 10)) + " rsync"
	if sudo {
		command = "sudo -- " + command
	}
	return command, nil
}

func configureRsyncTreeProof(command *RsyncTreeCommand, source RsyncTreeCommandSource, proof RsyncTreeNamespaceProof) error {
	if command == nil || proof.Filter == nil {
		return fmt.Errorf("%w: invalid namespace proof", backupasset.ErrInvalidState)
	}
	command.proofOutput = proof.Filter
	if source.Remote == nil {
		command.namespaceProofNonce = proof.Nonce
		return nil
	}
	policy, err := rsyncconfinement.LoadPolicyFromEnv()
	if err != nil {
		return err
	}
	if len(policy.SourceRoots) != 0 {
		return fmt.Errorf("%w: remote confined sender cannot enforce managed filesystem isolation", backupasset.ErrCapabilityUnavailable)
	}
	remoteCommand, err := BuildRsyncTreeGuardedSender(source.Remote.Path, proof.Nonce, proof.ForbiddenFilesystemID, proof.Expected, source.Remote.UseSudoRsync, proof.MaxEntries)
	if err != nil {
		return err
	}
	for i := 0; i+1 < len(command.Args); i++ {
		if command.Args[i] == "--rsync-path" {
			command.Args[i+1] = remoteCommand
			return nil
		}
		if command.Args[i] == "--" {
			command.Args = append(command.Args[:i], append([]string{"--rsync-path", remoteCommand}, command.Args[i:]...)...)
			return nil
		}
	}
	return fmt.Errorf("%w: managed Rsync operand boundary missing", backupasset.ErrInvalidState)
}
