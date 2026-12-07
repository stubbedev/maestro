package commandtest

import (
	"fmt"
	"slices"
	"strings"

	"github.com/stubbedev/maestro/internal/console"
	"github.com/stubbedev/maestro/internal/php"
)

func IsOwnCommand(c console.Commander) bool {
	return strings.HasPrefix(c.PHPClass(), `Maestro\Command\`)
}

func OwnCommands() []string {
	var names []string
	for _, nc := range NewApplication().All("") {
		if nc.Name == nc.Command.Base().Name() && IsOwnCommand(nc.Command) {
			names = append(names, nc.Name)
		}
	}
	slices.Sort(names)

	return names
}

func WithoutCommandsJSON(description string, names []string) (stripped string, removed int, err error) {
	decoded, err := php.JSONDecode(description, true)
	if err != nil {
		return "", 0, fmt.Errorf("decode the application description: %w", err)
	}
	data, ok := decoded.(*php.Array)
	if !ok {
		return "", 0, fmt.Errorf("the application description is a %T, not an object", decoded)
	}
	commands, err := arrayField(data, "commands")
	if err != nil {
		return "", 0, err
	}
	kept := php.NewArray()
	for _, c := range commands.All() {
		command, ok := c.(*php.Array)
		if !ok {
			return "", 0, fmt.Errorf("a command of the application description is a %T, not an object", c)
		}
		name, ok := command.Get("name")
		if !ok {
			return "", 0, fmt.Errorf("a command of the application description has no name: %v", command)
		}
		if !slices.Contains(names, php.ToString(name)) {
			kept.Append(command)
		}
	}
	data.Set("commands", kept)
	if err := withoutNamespaceCommands(data, names); err != nil {
		return "", 0, err
	}
	stripped, err = php.JSONEncode(data, 0)
	if err != nil {
		return "", 0, fmt.Errorf("encode the application description: %w", err)
	}

	return stripped, commands.Len() - kept.Len(), nil
}

func withoutNamespaceCommands(data *php.Array, names []string) error {
	if !data.Has("namespaces") {
		return nil
	}
	namespaces, err := arrayField(data, "namespaces")
	if err != nil {
		return err
	}
	for _, ns := range namespaces.All() {
		namespace, ok := ns.(*php.Array)
		if !ok {
			return fmt.Errorf("a namespace of the application description is a %T, not an object", ns)
		}
		commands, err := arrayField(namespace, "commands")
		if err != nil {
			return err
		}
		kept := php.NewArray()
		for _, name := range commands.All() {
			if !slices.Contains(names, php.ToString(name)) {
				kept.Append(name)
			}
		}
		namespace.Set("commands", kept)
	}

	return nil
}

func arrayField(a *php.Array, key string) (*php.Array, error) {
	v, ok := a.Get(key)
	if !ok {
		return nil, fmt.Errorf("the application description has no %q in %v", key, a)
	}
	field, ok := v.(*php.Array)
	if !ok {
		return nil, fmt.Errorf("%q of the application description is a %T, not an array", key, v)
	}

	return field, nil
}
