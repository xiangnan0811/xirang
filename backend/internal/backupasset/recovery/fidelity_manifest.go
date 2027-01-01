package recovery

import "xirang/backend/internal/backupasset/recoverytarget"

// Keep absent metadata absent for legacy points. Staging permissions describe
// the transport workspace, not the source file.
func setGuidedFidelity(item *recoverytarget.Item, mode, uid, gid *uint32, mtimeNS *int64, hardlinkGroup string) error {
	item.Mode, item.UID, item.GID = mode, uid, gid
	item.MtimeNS, item.HardlinkGroup = mtimeNS, hardlinkGroup
	if !recoverytarget.ValidFidelity([]recoverytarget.Item{*item}) {
		return ErrRecoverySourceChanged
	}
	return nil
}
