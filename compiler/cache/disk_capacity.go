package cache

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"
)

func (b *DiskBackend) publish(id *ActionID, entry Entry, data []byte, writeOutput bool) error {
	return b.withWriteLock(func() error {
		output, err := b.cachePath(objectDirectory, entry.Output.String())
		if err != nil {
			return err
		}
		previousOutput, err := recordSize(output)
		if err != nil {
			return err
		}
		outputBytes := previousOutput
		var encoded []byte
		if writeOutput {
			_, valid, _ := b.GetOutput(entry.Output)
			if !valid {
				encoded, err = encodeDiskOutput(data)
				if err != nil {
					return err
				}
				outputBytes = int64(len(encoded))
			}
		}
		if outputBytes == 0 {
			return nil
		}
		var action string
		var actionBytes, previousAction int64
		if id != nil {
			action, err = b.cachePath(actionDirectory, id.String())
			if err != nil {
				return err
			}
			previousAction, err = recordSize(action)
			if err != nil {
				return err
			}
			actionBytes = entrySize
		}
		if outputBytes > b.maxBytes-actionBytes {
			return nil
		}
		size, err := b.diskSize()
		if err != nil {
			return err
		}
		delta := outputBytes - previousOutput + actionBytes - previousAction
		if size > b.maxBytes-delta {
			size, err = b.evict(b.maxBytes-delta, time.Time{}, action, output)
			if err != nil {
				return err
			}
			if action != "" {
				currentAction, err := recordSize(action)
				if err != nil {
					return err
				}
				delta += previousAction - currentAction
			}
			if size > b.maxBytes-delta {
				return nil
			}
		}
		if encoded == nil && action == "" {
			return nil
		}
		// Invalidate the total before changing records. A process interrupted
		// between writes leaves a complete object or pair and a recount on reuse.
		if err := b.invalidateSize(); err != nil {
			return err
		}
		if encoded != nil {
			if err := atomicWrite(output, encoded); err != nil {
				return err
			}
		}
		if action != "" {
			data := []byte(fmt.Sprintf("%s %s %s %020d\n", entryVersion, id.String(), entry.Output.String(), entry.Size))
			if err := atomicWrite(action, data); err != nil {
				return err
			}
		}
		return b.putSize(size + delta)
	})
}

func recordSize(name string) (int64, error) {
	info, err := os.Stat(name)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func (b *DiskBackend) diskSize() (int64, error) {
	if data, err := os.ReadFile(filepath.Join(b.root, "size")); err == nil {
		if size, err := strconv.ParseInt(string(data), 10, 64); err == nil && size >= 0 {
			return size, nil
		}
	}
	stats, err := b.Inspect()
	return stats.Bytes, err
}

func (b *DiskBackend) invalidateSize() error {
	err := os.Remove(filepath.Join(b.root, "size"))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func (b *DiskBackend) putSize(size int64) error {
	return atomicWrite(filepath.Join(b.root, "size"), []byte(strconv.FormatInt(size, 10)))
}

func (b *DiskBackend) evict(target int64, cutoff time.Time, keepAction, keepOutput string) (int64, error) {
	actions, err := b.records(actionDirectory)
	if err != nil {
		return 0, err
	}
	objects, err := b.records(objectDirectory)
	if err != nil {
		return 0, err
	}
	if err := b.invalidateSize(); err != nil {
		return 0, err
	}
	refs := make(map[string][]diskRecord)
	for _, action := range actions {
		if action.size != entrySize {
			continue
		}
		raw, err := os.ReadFile(action.name)
		if err != nil {
			return 0, err
		}
		if id, err := ParseActionID(action.key); err == nil {
			if entry, err := decodeEntry(id, raw); err == nil {
				output := entry.Output.String()
				refs[output] = append(refs[output], action)
			}
		}
	}
	var size int64
	records := slices.Concat(actions, objects)
	for _, record := range records {
		size += record.size
	}
	slices.SortFunc(records, func(a, b diskRecord) int { return a.modTime.Compare(b.modTime) })
	remove := func(record diskRecord) error {
		if err := os.Remove(record.name); err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		size -= record.size
		// Evicting the old output can remove the action being replaced.
		// Its space is reserved for the replacement, so it frees no capacity.
		if record.name == keepAction {
			target -= record.size
		}
		return nil
	}
	for _, record := range records {
		if size <= target && (cutoff.IsZero() || !record.modTime.Before(cutoff)) {
			break
		}
		if record.name == keepAction || record.name == keepOutput {
			continue
		}
		if record.object {
			for _, action := range refs[record.key] {
				if err := remove(action); err != nil {
					return 0, err
				}
			}
		}
		if err := remove(record); err != nil {
			return 0, err
		}
	}
	return size, b.putSize(size)
}
