package shell

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// packageData is the data folder of the packaged WebApps, in the home folder.
// Windows keeps what a package writes under AppData from the browser and the
// agents it starts, and removes it with the package.
const packageData = ".webapps-shell"

var errMoveBusy = errors.New("WebApps from the earlier installer is still open or working. Close its window, let any work finish, then open WebApps again. Your apps and data then move to this version")

// adoptData gives the packaged WebApps what the installer's WebApps kept, the
// first time it opens. A folder named by the person is never looked past.
func adoptData(ctx context.Context, addr, data string) error {
	if !packaged() || data != DefaultData() {
		return nil
	}
	local, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	return moveData(ctx, addr, filepath.Join(local, "webapps-shell"), data)
}

// moveData renames the data folder old to data, whole or not at all, unless
// data has anything already. A shell running there is asked to step down.
func moveData(ctx context.Context, addr, old, data string) error {
	if entries, err := os.ReadDir(data); err == nil && len(entries) > 0 {
		return nil
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if _, err := os.Stat(filepath.Join(old, "apps")); errors.Is(err, fs.ErrNotExist) {
		return nil // no WebApps was here
	} else if err != nil {
		return err
	}
	// Its window has files open in the folder, and would lose its shell.
	if windowOpen(old) {
		return errMoveBusy
	}
	if tok, err := storedToken(old); err == nil {
		client := launcherClient()
		_, err = launchTicket(ctx, client, addr, tok, old, launcher{update: true})
		client.CloseIdleConnections()
		if err == nil {
			return errMoveBusy // it works, so it didn't step down
		}
		if errors.Is(err, errHandedOver) {
			if err := awaitProfile(ctx, old); err != nil {
				return err
			}
		}
	}
	// One at another address holds its profile too.
	lock, err := lockProfile(old)
	if err != nil {
		return errMoveBusy
	}
	if err := lock.Close(); err != nil {
		return err
	}
	if err := os.Remove(data); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := whenFree(ctx, func() error { return os.Rename(old, data) }); err != nil {
		return fmt.Errorf("your apps and data are still in %s, as they could not be moved to %s: %w", old, data, err)
	}
	slog.Info("The apps and data moved", "from", old, "to", data)
	return nil
}

// whenFree tries move until it works, for a short while. Windows moves no
// folder with an open file in it, and a shell that let its profile go has its
// log open until it has ended, as a closed browser has some of its files.
func whenFree(ctx context.Context, move func() error) error {
	wait, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		err := move()
		if err == nil {
			return nil
		}
		select {
		case <-wait.Done():
			return err
		case <-time.After(100 * time.Millisecond):
		}
	}
}
