package doctor

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
)

// caddySocketAccessCheck verifies that the Drydock service user can read and
// write the Caddy admin socket, not merely that the process running doctor can
// reach it (for example when doctor runs as root).
func caddySocketAccessCheck(path, username string) Check {
	check := Check{ID: "caddy.socket.access", Label: "Caddy admin socket access", Critical: true}
	path = strings.TrimSpace(path)
	username = strings.TrimSpace(username)
	if path == "" {
		check.Status = StatusFail
		check.Message = "socket path is empty"
		return check
	}
	if username == "" {
		username = "drydock"
	}
	info, err := os.Stat(path)
	if err != nil {
		check.Status = StatusFail
		check.Message = fmt.Sprintf("%s: %v", path, err)
		return check
	}
	if info.Mode()&os.ModeSocket == 0 {
		check.Status = StatusFail
		check.Message = fmt.Sprintf("%s is not a Unix socket", path)
		return check
	}
	uid, gids, err := lookupUserIdentity(username)
	if err != nil {
		check.Critical = false
		check.Status = StatusWarn
		check.Message = fmt.Sprintf("cannot verify service user %s: %v", username, err)
		return check
	}
	ownerUID, ownerGID, ok := fileIdentity(info)
	if !ok {
		check.Status = StatusWarn
		check.Message = fmt.Sprintf("cannot inspect ownership of %s on this platform", path)
		return check
	}
	if !modeAllowsReadWrite(info, ownerUID, ownerGID, uid, gids) {
		check.Status = StatusFail
		check.Message = fmt.Sprintf("%s is not readable and writable by service user %s (mode %04o, owner %d:%d)",
			path, username, info.Mode().Perm(), ownerUID, ownerGID)
		return check
	}
	parent := filepath.Dir(path)
	if parentInfo, err := os.Stat(parent); err == nil {
		parentUID, parentGID, ok := fileIdentity(parentInfo)
		if ok && !modeAllowsSearch(parentInfo, parentUID, parentGID, uid, gids) {
			check.Status = StatusFail
			check.Message = fmt.Sprintf("%s is not searchable by service user %s (mode %04o, owner %d:%d)",
				parent, username, parentInfo.Mode().Perm(), parentUID, parentGID)
			return check
		}
	}
	check.Status = StatusOK
	check.Message = fmt.Sprintf("%s is readable and writable by service user %s (mode %04o)",
		path, username, info.Mode().Perm())
	return check
}

func lookupUserIdentity(username string) (uint32, []uint32, error) {
	account, err := user.Lookup(username)
	if err != nil {
		return 0, nil, err
	}
	uid64, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil {
		return 0, nil, fmt.Errorf("invalid uid %q: %w", account.Uid, err)
	}
	gid64, err := strconv.ParseUint(account.Gid, 10, 32)
	if err != nil {
		return 0, nil, fmt.Errorf("invalid gid %q: %w", account.Gid, err)
	}
	gids := []uint32{uint32(gid64)}
	seen := map[uint32]struct{}{uint32(gid64): {}}
	if groupIDs, err := account.GroupIds(); err == nil {
		for _, raw := range groupIDs {
			parsed, parseErr := strconv.ParseUint(raw, 10, 32)
			if parseErr != nil {
				continue
			}
			gid := uint32(parsed)
			if _, exists := seen[gid]; exists {
				continue
			}
			seen[gid] = struct{}{}
			gids = append(gids, gid)
		}
	}
	return uint32(uid64), gids, nil
}

func modeForUser(info os.FileInfo, ownerUID, ownerGID, uid uint32, gids []uint32) os.FileMode {
	perm := info.Mode().Perm()
	if uid == ownerUID {
		return (perm >> 6) & 0o7
	}
	for _, gid := range gids {
		if gid == ownerGID {
			return (perm >> 3) & 0o7
		}
	}
	return perm & 0o7
}

func modeAllowsReadWrite(info os.FileInfo, ownerUID, ownerGID, uid uint32, gids []uint32) bool {
	bits := modeForUser(info, ownerUID, ownerGID, uid, gids)
	return bits&0o6 == 0o6
}

func modeAllowsSearch(info os.FileInfo, ownerUID, ownerGID, uid uint32, gids []uint32) bool {
	bits := modeForUser(info, ownerUID, ownerGID, uid, gids)
	return bits&0o1 == 0o1
}
