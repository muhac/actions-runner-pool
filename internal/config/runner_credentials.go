package config

import (
	"fmt"
	"text/template"
	"text/template/parse"
)

// Find substitutions in the template itself. A placeholder in a comment
// or quoted string cannot provide a credential to the runner.
func runnerCredentialPlaceholders(command []string) (registrationToken, jitConfig bool, err error) {
	recordField := func(field string) {
		switch field {
		case "RegistrationToken":
			registrationToken = true
		case "JITConfig":
			jitConfig = true
		}
	}
	var inspectPipe func(*parse.PipeNode)
	inspectPipe = func(pipe *parse.PipeNode) {
		if pipe == nil {
			return
		}
		for _, cmd := range pipe.Cmds {
			for _, arg := range cmd.Args {
				switch arg := arg.(type) {
				case *parse.FieldNode:
					recordField(arg.Ident[0])
				case *parse.VariableNode:
					if len(arg.Ident) > 1 {
						recordField(arg.Ident[1])
					}
				case *parse.ChainNode:
					if len(arg.Field) > 0 {
						recordField(arg.Field[0])
					}
				case *parse.PipeNode:
					inspectPipe(arg)
				}
			}
		}
	}
	var visit func(*template.Template, *parse.ListNode, map[string]bool)
	visit = func(tmpl *template.Template, list *parse.ListNode, seen map[string]bool) {
		if list == nil {
			return
		}
		for _, node := range list.Nodes {
			switch node := node.(type) {
			case *parse.ActionNode:
				inspectPipe(node.Pipe)
			case *parse.TemplateNode:
				inspectPipe(node.Pipe)
				if called := tmpl.Lookup(node.Name); called != nil && !seen[node.Name] {
					seen[node.Name] = true
					visit(tmpl, called.Tree.Root, seen)
				}
			case *parse.IfNode:
				inspectPipe(node.Pipe)
				visit(tmpl, node.List, seen)
				visit(tmpl, node.ElseList, seen)
			case *parse.WithNode:
				inspectPipe(node.Pipe)
				visit(tmpl, node.List, seen)
				visit(tmpl, node.ElseList, seen)
			case *parse.RangeNode:
				inspectPipe(node.Pipe)
				visit(tmpl, node.List, seen)
				visit(tmpl, node.ElseList, seen)
			}
		}
	}
	for i, arg := range command {
		tmpl, err := template.New("arg").Parse(arg)
		if err != nil {
			return false, false, fmt.Errorf("RUNNER_COMMAND has an invalid template at argument %d", i)
		}
		visit(tmpl, tmpl.Tree.Root, map[string]bool{tmpl.Name(): true})
	}
	return registrationToken, jitConfig, nil
}
