package checker

// RoutineDescription is the protocol representation of one listable routine.
// Path is the complete logical path of its routine directory; State is nil
// when the declaration names no execution state.
type RoutineDescription struct {
	Path        string  `json:"path"`
	Name        string  `json:"name"`
	Cron        string  `json:"cron"`
	State       *string `json:"state"`
	Description string  `json:"description"`
}

// ListRoutines returns every listable routine of the snapshot, ordered by the
// UTF-8 bytes of its routine directory path, and the routine directories that
// are present but not listable. The second list never explains why: the
// snapshot's validation findings do.
func (s *Snapshot) ListRoutines() (listable []RoutineDescription, unlistable []string) {
	listable, unlistable = []RoutineDescription{}, []string{}
	if s == nil {
		return listable, unlistable
	}
	for _, routine := range s.Routines {
		if routine == nil {
			continue
		}
		if !routine.Listable {
			unlistable = append(unlistable, routine.Path)
			continue
		}
		description := RoutineDescription{
			Path: routine.Path, Name: routine.Name, Cron: routine.Cron, Description: routine.Description,
		}
		if routine.State != nil {
			state := *routine.State
			description.State = &state
		}
		listable = append(listable, description)
	}
	return listable, unlistable
}

// ListRetiredRoutines returns the logical path of every retired declaration
// of the snapshot, ordered by its UTF-8 bytes. A retired declaration is the
// single-file form of routine/v1: it is ignored, never listable, and
// reported by the advisory W905.
func (s *Snapshot) ListRetiredRoutines() []string {
	if s == nil {
		return []string{}
	}
	return append([]string{}, s.RetiredRoutines...)
}
