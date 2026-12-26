package repo

import (
	"encoding/json"
	"errors"
	"time"

	"agentflow/internal/domain"
	"gorm.io/gorm"
)

// Stored in the existing inventory JSON only. The daemon cannot supply
// this field, and neither it nor any public runner view receives it.
type windowsInventory struct {
	domain.RunnerRuntime
	Probe string `json:"pendingCatalogProbe,omitempty"`
}

func windowsInventoryFromRow(row runnerRow) windowsInventory {
	var items []windowsInventory
	if json.Unmarshal(row.Runtimes, &items) != nil || len(items) != 1 {
		return windowsInventory{}
	}
	return items[0]
}

// Disconnect invalidates both the live identity and any outstanding probe.
// Recheck a timeout under the lock so a newer heartbeat is not lost.
func (r *RunnersRepo) markWindowsOffline(id string, cutoff *time.Time, now time.Time) error {
	return r.DB.Transaction(func(tx *gorm.DB) error {
		row, err := r.lockRunner(tx, id)
		if err != nil {
			return err
		}
		if row.OS != "windows" || cutoff != nil && (row.LastSeenAt == nil || !row.LastSeenAt.Before(*cutoff)) {
			return nil
		}
		var offline []domain.RunnerRuntime
		if rt := windowsInventoryFromRow(row); rt.Provider == "codex" {
			offline = []domain.RunnerRuntime{domain.WindowsCodexCatalog{}.Runtime("codex.exe")}
			if rt.Status == domain.RuntimeStatusDisabled {
				offline[0].Status = domain.RuntimeStatusDisabled
			}
		}
		if err := tx.Model(&runnerRow{}).Where("id = ?", id).Updates(map[string]any{
			"status": domain.RunnerStatusOffline, "runtimes": jsonBytes(offline), "login_model_catalogs": nil, "updated_at": now,
		}).Error; err != nil {
			return err
		}
		return r.recheckWindowsQueue(tx, id, now)
	})
}

// Reserve a revision before sending the RPC. No row lock is held across
// I/O. A newer discovery, disconnect or revocation invalidates the reply.
func (r *RunnersRepo) BeginWindowsCatalogProbe(id string, ownerID int64, revision string) error {
	return r.DB.Transaction(func(tx *gorm.DB) error {
		row, err := r.lockRunner(tx, id)
		if err != nil {
			return err
		}
		runner := runnerFromRow(row)
		if revision == "" || runner.OwnerUserID != ownerID || !runner.CanProbeWindowsCodex() {
			return ErrRunnerNotFound
		}
		inv := windowsInventoryFromRow(row)
		inv.Probe = revision
		return tx.Model(&runnerRow{}).Where("id = ?", id).Update("runtimes", jsonBytes([]windowsInventory{inv})).Error
	})
}

func (r *RunnersRepo) FinishWindowsCatalogProbe(id string, ownerID int64, revision string, catalog domain.WindowsCodexCatalog) error {
	return r.finishWindowsCatalogProbe(id, ownerID, revision, catalog, false)
}

func (r *RunnersRepo) CancelWindowsCatalogProbe(id string, ownerID int64, revision string) error {
	return r.finishWindowsCatalogProbe(id, ownerID, revision, domain.WindowsCodexCatalog{}, true)
}

func (r *RunnersRepo) finishWindowsCatalogProbe(id string, ownerID int64, revision string, catalog domain.WindowsCodexCatalog, busy bool) error {
	var rejected bool
	err := r.DB.Transaction(func(tx *gorm.DB) error {
		row, err := r.lockRunner(tx, id)
		if err != nil {
			return err
		}
		runner, inv := runnerFromRow(row), windowsInventoryFromRow(row)
		if revision == "" || revision != inv.Probe || runner.OwnerUserID != ownerID || !runner.CanProbeWindowsCodex() {
			return ErrRunnerNotFound
		}
		if busy {
			inv.Probe = ""
			return tx.Model(&runnerRow{}).Where("id = ?", id).Update("runtimes", jsonBytes([]windowsInventory{inv})).Error
		}
		if !catalog.Valid() || inv.WindowsCodexReady() && inv.WindowsIdentity != catalog.Identity {
			catalog = domain.WindowsCodexCatalog{}
			rejected = true
		}
		var models map[string][]domain.CLIModel
		if !rejected {
			models = map[string][]domain.CLIModel{"codex": catalog.Models}
		}
		now := time.Now().UTC()
		if err := tx.Model(&runnerRow{}).Where("id = ?", id).Updates(map[string]any{
			"runtimes":             jsonBytes([]domain.RunnerRuntime{catalog.RuntimeForRunner("codex.exe", runner.RunnerVersion)}),
			"login_model_catalogs": jsonBytes(models), "updated_at": now,
		}).Error; err != nil {
			return err
		}
		return r.recheckWindowsQueue(tx, id, now)
	})
	if err == nil && rejected {
		return errors.New("Windows Codex 登录、工作区或模型目录无法核验，请重新探测")
	}
	return err
}

// Heartbeats can maintain or revoke a catalog. Only a completed owner
// query can publish one. Reconnecting requires a fresh owner verification.
func reconcileWindowsInventory(row runnerRow, next []domain.RunnerRuntime, values map[string]any) {
	old := windowsInventoryFromRow(row)
	_, rebind := values["session_token_hash"]
	_, heartbeat := values["last_seen_at"]
	version, reported := values["runner_version"].(string)
	if old.Status == domain.RuntimeStatusDisabled && (rebind || heartbeat || len(next) == 0) {
		// Only an explicit owner action can undo a disable.
		next = []domain.RunnerRuntime{{Status: domain.RuntimeStatusDisabled}}
	}
	// A hot update may reuse the binding but invalidates the old account
	// and probe, even if the CLI and both identity aliases are unchanged.
	if !rebind && (!reported || version == row.RunnerVersion) && row.Status == domain.RunnerStatusOnline &&
		len(next) == 1 && next[0].WindowsCodexInventoryFor(row.RunnerVersion) {
		if old.WindowsCodexReadyFor(row.RunnerVersion) && old.WindowsIdentity == next[0].WindowsIdentity ||
			old.Status == domain.RuntimeStatusOffline && old.Probe != "" {
			delete(values, "runtimes")
			return
		}
	}
	if len(next) == 1 {
		status := next[0].Status
		rt := domain.WindowsCodexCatalog{}.Runtime("codex.exe")
		if status == domain.RuntimeStatusDisabled {
			rt.Status = status
		}
		next = []domain.RunnerRuntime{rt}
	}
	values["runtimes"] = jsonBytes(next)
	values["login_model_catalogs"] = nil
}
