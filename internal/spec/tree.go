package spec

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
)

// Command is one generated command: actindo <module> <resource…> <verb>.
type Command struct {
	Module   string
	Resource []string // literal path segments below the module, possibly empty
	Verb     string
	Op       *Operation
	// Fixed means the API set the name (x-actindo-command); it is never renamed.
	Fixed bool
}

// Name returns the command words below the module, e.g. "price-lists entries get".
func (c *Command) Name() string {
	return strings.Join(append(append([]string{}, c.Resource...), c.Verb), " ")
}

// FullName returns the command words including the module.
func (c *Command) FullName() string { return c.Module + " " + c.Name() }

// Args returns the positional arguments: the path parameters in path order.
func (c *Command) Args() []Parameter { return c.Op.PathParams() }

const apiPrefix = "/api/v1/"

// Build derives the commands of one module from its OpenAPI view.
//
// Naming rules (documented in README and covered by tests):
//
//  1. Only paths below /api/v1/ become commands. The resource is the path
//     below /api/v1/<module>/ (or below /api/v1/ for paths of other prefixes
//     a module view carries, such as /api/v1/devices in warehousing).
//  2. Literal segments form the resource; path parameters become positional
//     arguments.
//  3. Verb: GET on a path ending in a parameter → get, other GET → list,
//     PUT → put, PATCH → update, DELETE → delete, QUERY → search (the
//     trailing "search" segment is dropped). A QUERY on a path not ending in
//     "search" is named after its last segment, like a POST.
//  4. POST on a collection (the path has other methods or other paths extend
//     it) → create. Any other POST is named after its last segment (archive,
//     cancel, …), which then leaves the resource.
//  5. Deprecated POST twins of QUERY operations are skipped: the CLI always
//     sends QUERY.
//  6. Collisions (two operations, one name) are resolved by a fixed rule; see
//     resolveCollisions.
//  7. A verb that equals a sub-resource name of the same resource gets the
//     suffix "-op" (none on today's spec; guarded by a test).
//  8. An operation with x-actindo-command takes those words verbatim. It
//     stays out of rules 6 and 7 and is never renamed; its words count as
//     resources for rule 7. A derived name equal to a set name yields: it
//     gets the next free numeric suffix. A set name that equals another set
//     name or a resource is an error.
func Build(module string, doc *Document) ([]*Command, error) {
	ops, err := doc.Operations()
	if err != nil {
		return nil, err
	}
	var derived, fixed []*Command
	for _, op := range ops {
		if !strings.HasPrefix(op.Path, apiPrefix) {
			continue
		}
		if op.Method == "post" && op.Deprecated && doc.HasMethod(op.Path, "query") {
			continue
		}
		if commandWords.MatchString(op.Command) {
			words := strings.Split(op.Command, " ")
			fixed = append(fixed, &Command{
				Module: module, Resource: words[:len(words)-1], Verb: words[len(words)-1], Op: op, Fixed: true,
			})
			continue
		}
		derived = append(derived, name(module, doc, op))
	}
	resolveCollisions(derived)
	yieldToFixed(derived, fixed)
	cmds := append(derived, fixed...)
	if err := resolveNodeConflicts(cmds); err != nil {
		return nil, err
	}
	sort.Slice(cmds, func(i, j int) bool { return cmds[i].Name() < cmds[j].Name() })
	if err := checkUnique(cmds); err != nil {
		return nil, err
	}
	return cmds, nil
}

func segments(module, path string) []string {
	rest := strings.TrimPrefix(path, apiPrefix)
	if rest == module || strings.HasPrefix(rest, module+"/") {
		rest = strings.TrimPrefix(rest, module)
	}
	var segs []string
	for _, s := range strings.Split(rest, "/") {
		if s != "" {
			segs = append(segs, s)
		}
	}
	return segs
}

func name(module string, doc *Document, op *Operation) *Command {
	segs := segments(module, op.Path)
	var lit []string
	for _, s := range segs {
		if _, isParam := paramName(s); !isParam {
			lit = append(lit, s)
		}
	}
	endsInParam := len(segs) > 0 && isParamSeg(segs[len(segs)-1])
	popLast := func() string {
		v := lit[len(lit)-1]
		lit = lit[:len(lit)-1]
		return v
	}
	var verb string
	switch op.Method {
	case "get":
		if endsInParam {
			verb = "get"
		} else {
			verb = "list"
		}
	case "put":
		verb = "put"
	case "patch":
		verb = "update"
	case "delete":
		verb = "delete"
	case "query":
		switch {
		case endsInParam || len(lit) == 0:
			verb = "search"
		case lit[len(lit)-1] == "search":
			popLast()
			verb = "search"
		default:
			verb = popLast()
		}
	case "post":
		if endsInParam || len(lit) == 0 || isCollection(doc, op.Path) {
			verb = "create"
		} else {
			verb = popLast()
		}
	}
	return &Command{Module: module, Resource: lit, Verb: verb, Op: op}
}

// isCollection reports whether a POST path is a collection rather than an
// action: it has other methods, or other paths extend it.
func isCollection(doc *Document, path string) bool {
	for m := range doc.Paths[path] {
		if m != "post" && m != "parameters" && m != "summary" && m != "description" && !strings.HasPrefix(m, "x-") {
			return true
		}
	}
	for p := range doc.Paths {
		if strings.HasPrefix(p, path+"/") {
			return true
		}
	}
	return false
}

func isParamSeg(s string) bool {
	_, ok := paramName(s)
	return ok
}

// resolveCollisions renames commands that share a name.
//
// Within a group of operations that map to the same command:
//
//   - For put, update and delete, the operation on a single entity (its path
//     ends in a parameter) keeps the plain verb; one on a collection gets the
//     suffix "-all" (e.g. "members delete" removes one member, "members
//     delete-all" every member).
//   - Otherwise the operation with the fewest path parameters keeps the plain
//     verb, and each other gets "-by-<param>", named after its first path
//     parameter the plain one lacks (e.g. "barcodes list" and
//     "barcodes list-by-sku").
//   - If names still collide, every operation but the first in path order gets
//     a numeric suffix ("-2", "-3", …).
func resolveCollisions(cmds []*Command) {
	for _, group := range groups(cmds) {
		sort.SliceStable(group, func(i, j int) bool {
			ni, nj := len(group[i].Op.PathParams()), len(group[j].Op.PathParams())
			if ni != nj {
				return ni < nj
			}
			return group[i].Op.Path < group[j].Op.Path
		})
		base := group[0].Verb
		switch base {
		case "put", "update", "delete":
			for _, c := range group {
				if !strings.HasSuffix(c.Op.Path, "}") {
					c.Verb = base + "-all"
				}
			}
		default:
			plain := map[string]bool{}
			for _, p := range group[0].Op.PathParams() {
				plain[p.Name] = true
			}
			for _, c := range group[1:] {
				for _, p := range c.Op.PathParams() {
					if !plain[p.Name] {
						c.Verb = base + "-by-" + Kebab(p.Name)
						break
					}
				}
			}
		}
	}
	for _, group := range groups(cmds) {
		sort.SliceStable(group, func(i, j int) bool { return group[i].Op.Path < group[j].Op.Path })
		for i, c := range group[1:] {
			c.Verb = fmt.Sprintf("%s-%d", c.Verb, i+2)
		}
	}
}

// commandWords is the form of an x-actindo-command value; the API refuses any
// other. A value that does not match is ignored and the name derived.
var commandWords = regexp.MustCompile(`^[a-z][a-z0-9-]*(?: [a-z][a-z0-9-]*)*$`)

// yieldToFixed renames a derived command whose name a set name (rule 8)
// takes: it gets the next free numeric suffix.
func yieldToFixed(derived, fixed []*Command) {
	if len(fixed) == 0 {
		return
	}
	taken := map[string]bool{}
	setNames := map[string]bool{}
	for _, c := range fixed {
		setNames[c.Name()] = true
	}
	for _, c := range derived {
		taken[c.Name()] = true
	}
	for k := range setNames {
		taken[k] = true
	}
	for _, c := range derived {
		if !setNames[c.Name()] {
			continue
		}
		base := c.Verb
		for i := 2; ; i++ {
			c.Verb = fmt.Sprintf("%s-%d", base, i)
			if !taken[c.Name()] {
				break
			}
		}
		taken[c.Name()] = true
	}
}

func groups(cmds []*Command) [][]*Command {
	by := map[string][]*Command{}
	var keys []string
	for _, c := range cmds {
		k := c.Name()
		if _, ok := by[k]; !ok {
			keys = append(keys, k)
		}
		by[k] = append(by[k], c)
	}
	sort.Strings(keys)
	var out [][]*Command
	for _, k := range keys {
		if len(by[k]) > 1 {
			out = append(out, by[k])
		}
	}
	return out
}

// resolveNodeConflicts renames a derived verb that equals a sub-resource of
// the same resource, since one command word cannot be both. A set name
// (rule 8) is not renamed: there the conflict is an error.
func resolveNodeConflicts(cmds []*Command) error {
	children := map[string]map[string]bool{}
	for _, c := range cmds {
		for i := range c.Resource {
			parent := strings.Join(c.Resource[:i], " ")
			if children[parent] == nil {
				children[parent] = map[string]bool{}
			}
			children[parent][c.Resource[i]] = true
		}
	}
	for _, c := range cmds {
		if !children[strings.Join(c.Resource, " ")][c.Verb] {
			continue
		}
		if c.Fixed {
			return fmt.Errorf("command %q (%s %s) is also a resource", c.FullName(), strings.ToUpper(c.Op.Method), c.Op.Path)
		}
		c.Verb += "-op"
	}
	return nil
}

func checkUnique(cmds []*Command) error {
	seen := map[string]*Command{}
	for _, c := range cmds {
		if prev, ok := seen[c.Name()]; ok {
			return fmt.Errorf("command %q maps to both %s %s and %s %s", c.FullName(),
				strings.ToUpper(prev.Op.Method), prev.Op.Path, strings.ToUpper(c.Op.Method), c.Op.Path)
		}
		seen[c.Name()] = c
	}
	return nil
}

// Kebab turns a parameter name such as "sessionId" or "price_list" into
// "session-id" / "price-list".
func Kebab(s string) string {
	var b strings.Builder
	rs := []rune(s)
	for i, r := range rs {
		switch {
		case r == '_' || r == ' ' || r == '.':
			b.WriteByte('-')
		case unicode.IsUpper(r):
			if i > 0 && rs[i-1] != '_' && rs[i-1] != '-' && (unicode.IsLower(rs[i-1]) || unicode.IsDigit(rs[i-1]) ||
				(i+1 < len(rs) && unicode.IsLower(rs[i+1]))) {
				b.WriteByte('-')
			}
			b.WriteRune(unicode.ToLower(r))
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
