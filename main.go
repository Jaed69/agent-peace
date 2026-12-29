// aforo decides how much work this laptop can take right now: how many coding
// subagents, how many heavy commands, and how much memory the agents may use.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
)

const help = `aforo: cuánto trabajo aguanta esta máquina ahora mismo.

  aforo [estado] [--json]   resumen de la máquina, los límites de este momento y lo que
                            gasta cada comando pesado en marcha
  aforo agente [--json]     ¿puede empezar otro subagente? (si dice sí, aparta el cupo)
  aforo pesado [--json]     ¿puede empezar este comando? (la orden va por la entrada estándar)
                            Quien espera va por orden. La extensión añade --turno (su sitio),
                            --chat y --mantener (permisos que aún tiene).
  aforo aprendido [--json]  lo que ha aprendido que gasta cada comando pesado
  aforo liberar ID          devuelve un permiso que ya no se usa (lo hace la extensión)
  aforo activar --todos     enciende el servicio y max_concurrency
  aforo apagar --todos      los devuelve como estaban
  aforo servicio [--soltar] ajusta el techo de memoria de los agentes (lo corre systemd);
                            --soltar devuelve los límites anteriores (sale con 1 si no puede)
  aforo instalar [--dry-run]     instala para tu usuario, sin root y apagado
  aforo desinstalar [--dry-run]  apaga todo y deja todo como estaba
  aforo ayuda               esta ayuda

Código de salida de agente y pesado: 0 si se puede, 1 si no.
Ajustes opcionales en ~/.config/aforo/config.json.
`

// options accepted by each command.
var commands = map[string][]string{
	"estado":      {"--json"},
	"agente":      {"--json", "--mantener", "--turno", "--chat"},
	"pesado":      {"--json", "--mantener", "--turno", "--chat"},
	"aprendido":   {"--json"},
	"activar":     {"--todos"},
	"apagar":      {"--todos"},
	"servicio":    {"--soltar"},
	"instalar":    {"--dry-run"},
	"desinstalar": {"--dry-run"},
	"docker-json": {"poner", "quitar"}, // used by docker/instalar-docker.sh
}

type options struct {
	flags map[string]bool
	asker asker
}

// takesValue are the options followed by their value.
var takesValue = []string{"--mantener", "--turno", "--chat"}

func run(args []string, in io.Reader, out, errOut io.Writer) int {
	command := "estado"
	if len(args) > 0 && args[0] != "--json" {
		command, args = args[0], args[1:]
	}
	if command == "ayuda" || command == "--help" || command == "-h" {
		fmt.Fprint(out, help)
		return 0
	}
	if command == "liberar" && len(args) == 1 {
		if err := release(args[0]); err != nil {
			fmt.Fprintf(errOut, "aforo: %v\n", err) // the approval expires by itself
		}
		return 0
	}
	accepted, known := commands[command]
	opts := options{flags: map[string]bool{}}
	for i := 0; known && i < len(args); i++ {
		switch {
		case !slices.Contains(accepted, args[i]):
			known = false
		case !slices.Contains(takesValue, args[i]):
			opts.flags[args[i]] = true
		case i+1 == len(args):
			known = false
		case args[i] == "--mantener":
			i++
			opts.asker.keep = append(opts.asker.keep, args[i])
		case args[i] == "--turno":
			i++
			opts.asker.turn = args[i]
		default: // --chat
			chat, err := strconv.Atoi(args[i+1])
			if known = err == nil && chat > 0; known {
				i++
				opts.asker.chat = chat
			}
		}
	}
	if !known {
		fmt.Fprintf(errOut, "aforo: no entiendo %q. Mira: aforo ayuda\n", strings.Join(append([]string{command}, args...), " "))
		return 2
	}

	switch command {
	case "estado":
		s := status(loadConfig(errOut))
		if opts.flags["--json"] {
			printJSON(out, s)
		} else {
			fmt.Fprint(out, s.text())
		}
	case "agente", "pesado":
		a := decide(command, in, opts.asker, errOut)
		if opts.flags["--json"] {
			printJSON(out, a)
		} else {
			fmt.Fprintln(out, a.text())
		}
		if !a.Allowed {
			return 1
		}
	case "aprendido":
		if opts.flags["--json"] {
			printJSON(out, learned())
		} else {
			printLearned(out, learned())
		}
	case "activar", "apagar":
		return toggle(command == "activar", opts, out, errOut)
	case "servicio":
		if opts.flags["--soltar"] {
			if err := releaseCeiling(); err != nil {
				fmt.Fprintf(errOut, "aforo: %v\n", err)
				return 1
			}
		} else {
			serve(errOut)
		}
	case "instalar":
		return install(opts.flags["--dry-run"], out, errOut)
	case "desinstalar":
		return uninstall(opts.flags["--dry-run"], out, errOut)
	case "docker-json":
		return dockerJSON(opts.flags["quitar"], in, out, errOut)
	}
	return 0
}

func printJSON(out io.Writer, value any) {
	encoder := json.NewEncoder(out)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value)
}

func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
