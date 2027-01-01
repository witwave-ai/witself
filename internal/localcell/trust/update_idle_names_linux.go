package trust

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"golang.org/x/sys/unix"
)

type idleNames struct {
	active         string
	inventoryBytes uint64
	revision       uint64
	text           string
	entry          installationEntryFound
	binding        idleServiceBinding
}

type idleServiceBinding struct {
	kind   serviceBindingKind
	record servicebinding.Record
	next   *servicebinding.Record
}

func (s *updateSession) lookIdleNames(expected HandoffJournal) (exact bool, err error) {
	err = s.use(func() error {
		names, err := s.readIdleNames(expected)
		if err == nil {
			exact = names.entry.text == names.text && names.binding.next == nil
		}
		return err
	})
	return exact, err
}

func (s *updateSession) readIdleNames(expected HandoffJournal) (names idleNames, err error) {
	if err := s.projectionCheck(expected, ""); err != nil {
		return names, err
	}
	for name, row := range expected.Generations {
		switch row.State {
		case "activating":
			return names, ReasonHandoffTransition
		case "activated":
			names.active, names.revision = name, row.Revision
		}
	}
	if names.active == "" {
		return names, ReasonHandoffTransition
	}
	generation, err := LoadGeneration(s.writer.root, names.active)
	if err != nil {
		return names, err
	}
	names.inventoryBytes = generation.InventoryBytes
	names.text = installationEntryText(names.active, generation.Host)
	if !installationEntryShape(names.text) {
		return names, ReasonEntryInvalid
	}
	names.entry, err = readInstallationEntry(s.writer.dir, installationEntryName)
	if err != nil {
		return names, err
	}
	if names.entry.kind == installationEntryForeign {
		return names, ReasonEntryInvalid
	}
	if names.entry.text != names.text {
		temporary, err := readInstallationEntry(s.writer.dir, installationEntryTemporary)
		if err != nil {
			return names, err
		}
		if temporary.kind == installationEntryForeign {
			return names, ReasonEntryInvalid
		}
	}
	names.binding, err = readIdleServiceBinding(s.writer.root, names.active, names.revision)
	if err != nil {
		return names, err
	}
	return names, s.projectionCheck(expected, "")
}

func readIdleServiceBinding(root, active string, revision uint64) (binding idleServiceBinding, err error) {
	binding.kind, binding.record, err = readServiceBinding(root)
	if err != nil {
		return binding, err
	}
	if binding.kind == serviceBindingForeign {
		return binding, ReasonServiceBindingInvalid
	}
	prior := binding.record
	exact := binding.kind == serviceBindingRecord && prior.Generation == active && prior.ActivationRevision == revision
	var want *servicebinding.Record
	switch {
	case exact:
	case binding.kind == serviceBindingRecord && prior.Revision != math.MaxUint64:
		want = &servicebinding.Record{Generation: active, ActivationRevision: revision, Revision: prior.Revision + 1}
	default:
		descriptor, err := readServiceDescriptor(root)
		switch {
		case errors.Is(err, os.ErrNotExist) && binding.kind == serviceBindingAbsent:
		case err != nil && !errors.Is(err, os.ErrNotExist):
			return binding, err
		case err == nil && descriptor.Adapter == "systemd-user" && descriptor.Payload.Host == filepath.Join(root, installationEntryName) && len(descriptor.Payload.Args) == 0:
			want = &servicebinding.Record{Generation: active, ActivationRevision: revision, Revision: 1}
		default:
			return binding, ReasonServiceBindingInvalid
		}
	}
	// The ordinary decision must agree with the prior and descriptor we accepted.
	right, next, err := judgeServiceBinding(root, active, revision)
	if err != nil {
		return binding, err
	}
	if right != exact || (next == nil) != (want == nil) || next != nil && *next != *want {
		return binding, ReasonServiceBindingInvalid
	}
	binding.next = next
	return binding, nil
}

func (binding idleServiceBinding) stageRevisions() (basis, movements uint64) {
	switch {
	case binding.next != nil && binding.next.Revision == 1:
		return 0, 2
	case binding.next != nil:
		return binding.record.Revision, 2
	case binding.kind == serviceBindingRecord:
		return binding.record.Revision, 1
	default:
		return 0, 0
	}
}

// stageDescriptor checks current references before the census projects the restored names.
func (s *updateSession) stageDescriptor(names idleNames) (string, error) {
	descriptor, err := readServiceDescriptor(s.writer.root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	var entry string
	if names.entry.kind == installationEntryValid {
		entry = strings.SplitN(names.entry.text, "/", 3)[1]
	}
	for _, name := range []string{entry, names.binding.record.Generation, descriptor.Payload.Generation} {
		if !validGenerationName(name) || name == names.active {
			continue
		}
		dir, _, err := openStageName(s.writer.dir, "payload/"+name, unix.O_PATH|unix.O_DIRECTORY)
		if err != nil {
			return "", stageObjectError(s.writer.root, name, ReasonGenerationInvalid)
		}
		_ = dir.Close()
	}
	return descriptor.Payload.Generation, nil
}

func expectIdleServiceBinding(root string, want idleServiceBinding) error {
	kind, record, err := readServiceBinding(root)
	if err == nil && (kind != want.kind || record != want.record) {
		return ReasonServiceBindingInvalid
	}
	return err
}

func (s *updateSession) restoreIdleNames(expected HandoffJournal) error {
	return s.use(func() (result error) {
		var mayHaveWritten bool
		defer func() {
			if result != nil && mayHaveWritten {
				s.failed = result
				s.pair.MarkPublicationUnproved()
			}
		}()
		names, err := s.readIdleNames(expected)
		if err != nil {
			return err
		}
		check := func(step string) error { return s.projectionCheck(expected, step) }
		entryRight := func() error { return expectInstallationEntry(s.writer.dir, installationEntryName, &names.text) }
		if names.entry.text == names.text {
			if err := settleProjection("entry", check, func() error {
				mayHaveWritten = true
				return s.writer.dir.Sync()
			}, entryRight); err != nil {
				return err
			}
		} else {
			var prior *string
			if names.entry.link() {
				prior = &names.entry.text
			}
			entry, err := writeInstallationEntry(s.ctx, s.writer, prior, names.text, check)
			mayHaveWritten = entry.MayHaveWritten
			if err != nil {
				return err
			}
		}
		checkBinding := func(step string) error {
			if err := check(step); err != nil {
				return err
			}
			return entryRight()
		}
		if err := checkBinding("idle names before binding"); err != nil {
			return err
		}
		root := s.writer.root
		binding, err := readIdleServiceBinding(root, names.active, names.revision)
		if err != nil {
			return err
		}
		switch {
		case binding.next != nil:
			published, err := publishServiceBinding(s.ctx, s.writer, *binding.next, RepublishResult{}, func(step string) error {
				if err := checkBinding(step); err != nil {
					return err
				}
				if step == "temporary binding.json" || step == "rename binding.json" {
					current, err := readIdleServiceBinding(root, names.active, names.revision)
					if err != nil {
						return err
					}
					if current.kind != binding.kind || current.record != binding.record || current.next == nil || *current.next != *binding.next {
						return ReasonServiceBindingInvalid
					}
				}
				return nil
			})
			mayHaveWritten = mayHaveWritten || published.BindingMayHaveWritten
			if err != nil {
				return err
			}
			binding = idleServiceBinding{kind: serviceBindingRecord, record: *binding.next}
			if err := checkBinding("binding readback"); err != nil {
				return err
			}
			if err := expectIdleServiceBinding(root, binding); err != nil {
				return err
			}
		case binding.kind == serviceBindingRecord:
			if err := settleProjection("binding", checkBinding, func() error {
				mayHaveWritten = true
				return syncInstallationDirectory(filepath.Join(root, "service"), nil)
			}, func() error { return expectIdleServiceBinding(root, binding) }); err != nil {
				return err
			}
		}
		if err := check("idle names final readback"); err != nil {
			return err
		}
		final, err := s.readIdleNames(expected)
		if err != nil {
			return err
		}
		if final.text != names.text || final.entry.text != names.text {
			return ReasonEntryInvalid
		}
		if final.binding.next != nil || final.binding.kind != binding.kind || final.binding.record != binding.record {
			return ReasonServiceBindingInvalid
		}
		return nil
	})
}
