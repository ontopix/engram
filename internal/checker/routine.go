package checker

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"

	"github.com/ontopix/engram/internal/documentprofile"
)

// routineFormat is the exact `engram` value of a v2 routine declaration.
const routineFormat = "routine/v2"

// parsedRoutine is the result of reading one ROUTINE.md.
type parsedRoutine struct {
	// Document is the parsed declaration. It is nil when the frontmatter
	// delimiters or YAML are unusable, which leaves the body unavailable.
	Document *documentprofile.Document
	// State is the execution-state name the declaration declares, or "" when
	// it declares none. A conforming name is reported even when the
	// declaration is otherwise invalid: annex-routines §3 compares declared
	// names across a snapshot whether or not their declarations are valid.
	State string
	// Name, Description, and Cron are set only for a valid declaration.
	Name        string
	Description string
	Cron        string
}

// routineError is one violated rule of the declaration profile. Its text is
// diagnostic detail; the normative identity is E309 at the declaration.
type routineError string

func (e routineError) Error() string { return string(e) }

// parseRoutineDeclaration checks the closed v2 routine declaration profile
// for the declaration of the routine directory named directoryName. It
// deliberately has no scheduler, clock, or runtime dependency: eligibility is
// configuration that can be validated from the declaration bytes alone.
func parseRoutineDeclaration(data []byte, directoryName string) (parsedRoutine, error) {
	document, err := documentprofile.Parse(data)
	if err != nil {
		return parsedRoutine{}, routineError("routine declaration must begin with parseable frontmatter: " + err.Error())
	}
	result := parsedRoutine{Document: document}

	root := document.YAML.Root
	if node, declared := root.Lookup("state"); declared {
		name, ok := nodeString(node, declared)
		if !ok || !documentprofile.ValidTypeSlug(name) {
			return result, routineError("state must be a string of 1-64 characters from [a-z0-9-] with no leading, trailing, or doubled hyphen")
		}
		result.State = name
	}
	for _, member := range root.Mapping {
		switch member.Key {
		case "engram", "name", "description", "cron", "state":
		default:
			return result, routineError(fmt.Sprintf("unknown frontmatter field %q: a routine declaration admits only engram, name, description, cron, and state", member.Key))
		}
	}
	format, ok := stringField(root, "engram")
	switch {
	case ok && format == "routine/v1":
		return result, routineError("engram is routine/v1, the retired single-file form: declare engram: " + routineFormat + " and add name and description")
	case !ok || format != routineFormat:
		return result, routineError("engram must be the string " + routineFormat)
	}
	name, ok := stringField(root, "name")
	if !ok || name != directoryName {
		return result, routineError(fmt.Sprintf("name must be the string %q, the name of the routine directory", directoryName))
	}
	description, err := documentprofile.Description(root)
	if err != nil {
		return result, routineError(err.Error())
	}
	cron, ok := stringField(root, "cron")
	if !ok || !validRoutineCron(cron) {
		return result, routineError("cron must be a string in the closed five-field UTC profile")
	}
	if len(bytes.Trim(document.BodyBytes(), " \t\n\r")) == 0 {
		return result, routineError("instructions body is empty")
	}
	result.Name, result.Description, result.Cron = name, description, cron
	return result, nil
}

// validRoutineCron implements annex-routines §4's closed five-field UTC
// profile. It checks syntax and domains only; evaluating eligibility against a
// clock is intentionally outside static validation.
func validRoutineCron(value string) bool {
	fields := strings.Split(value, " ")
	if len(fields) != 5 {
		return false
	}
	for index, domain := range [...]routineCronDomain{
		{minimum: 0, maximum: 59},
		{minimum: 0, maximum: 23},
		{minimum: 1, maximum: 31},
		{minimum: 1, maximum: 12},
		{minimum: 0, maximum: 6},
	} {
		if !validRoutineCronField(fields[index], domain) {
			return false
		}
	}
	// The profile deliberately avoids cron dialects that give day-of-month and
	// day-of-week implementation-specific OR/AND behavior.
	return fields[2] == "*" || fields[4] == "*"
}

type routineCronDomain struct {
	minimum int
	maximum int
}

func (d routineCronDomain) cardinality() int { return d.maximum - d.minimum + 1 }

func validRoutineCronField(field string, domain routineCronDomain) bool {
	if field == "" {
		return false
	}
	for _, item := range strings.Split(field, ",") {
		if !validRoutineCronItem(item, domain) {
			return false
		}
	}
	return true
}

func validRoutineCronItem(item string, domain routineCronDomain) bool {
	if item == "*" {
		return true
	}

	if slash := strings.IndexByte(item, '/'); slash >= 0 {
		if strings.Count(item, "/") != 1 || slash == 0 || slash == len(item)-1 {
			return false
		}
		base, stepText := item[:slash], item[slash+1:]
		cardinality := 0
		switch base {
		case "*":
			cardinality = domain.cardinality()
		default:
			first, last, ok := routineCronRange(base, domain)
			if !ok {
				return false
			}
			cardinality = last - first + 1
		}
		_, ok := routineCronInteger(stepText, 1, cardinality)
		return ok
	}

	if strings.ContainsRune(item, '-') {
		_, _, ok := routineCronRange(item, domain)
		return ok
	}
	_, ok := routineCronInteger(item, domain.minimum, domain.maximum)
	return ok
}

func routineCronRange(value string, domain routineCronDomain) (int, int, bool) {
	if strings.Count(value, "-") != 1 {
		return 0, 0, false
	}
	separator := strings.IndexByte(value, '-')
	if separator == 0 || separator == len(value)-1 {
		return 0, 0, false
	}
	first, firstOK := routineCronInteger(value[:separator], domain.minimum, domain.maximum)
	last, lastOK := routineCronInteger(value[separator+1:], domain.minimum, domain.maximum)
	return first, last, firstOK && lastOK && first <= last
}

// routineCronInteger accepts the profile's arbitrary-length unsigned ASCII
// decimal spelling. Leading zeroes are insignificant, so it normalizes before
// comparing to the small fixed field domains instead of overflowing a machine
// integer while parsing an otherwise valid value such as 0000001.
func routineCronInteger(value string, minimum, maximum int) (int, bool) {
	if value == "" {
		return 0, false
	}
	for index := 0; index < len(value); index++ {
		if value[index] < '0' || value[index] > '9' {
			return 0, false
		}
	}
	normalized := strings.TrimLeft(value, "0")
	if normalized == "" {
		normalized = "0"
	}
	limit := strconv.Itoa(maximum)
	if len(normalized) > len(limit) || len(normalized) == len(limit) && normalized > limit {
		return 0, false
	}
	parsed, err := strconv.Atoi(normalized)
	if err != nil || parsed < minimum {
		return 0, false
	}
	return parsed, true
}
