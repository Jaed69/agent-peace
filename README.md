# aforo

Cuánto trabajo aguanta esta laptop **ahora mismo** cuando corren muchos agentes de código
(Gentle Shell / pi). Ningún límite está escrito para una máquina en particular: todo sale de la
RAM, los núcleos y el estado del momento, así que sirve igual tras ampliar la RAM o en otra laptop.

- **Reserva** memoria para el sistema y el escritorio.
- **Subagentes**: deja empezar otro solo si cabe. Si no, el agente espera o sigue con otra cosa.
- **Comandos pesados** (suites de tests completas, builds): se turnan.
- **Techo de memoria** para los agentes: un servicio lo ajusta solo.

## Instalar

```sh
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o aforo .
./aforo instalar --dry-run   # muestra lo que haría
./aforo instalar             # sin root
aforo                        # resumen: límites de este momento y por qué
```

Hace falta `~/.local/bin` en el PATH. Las sesiones de pi abiertas lo toman al reiniciarse.

`instalar` copia el programa a `~/.local/bin/aforo`, activa `aforo.service`, escribe la extensión
`aforo.ts` en la carpeta del agente y pone `max_concurrency` en `subagents.json` (guarda el valor
anterior). Un `.pi/subagents.json` de un proyecto sigue mandando en ese proyecto.

Opcional, para limitar también los contenedores (pide confirmación antes de reiniciar Docker):

```sh
sudo bash docker/instalar-docker.sh
sudo bash docker/instalar-docker.sh --quitar
```

Si no reinicias Docker en ese momento, la próxima vez que lo corras te recuerda que está pendiente.
Si el reinicio falla, muestra dónde quedó la copia anterior y cómo deshacer. `--quitar` funciona
aunque `dockerd --validate` no.

## Pasarlo a un compañero

Basta el archivo `aforo` compilado: lleva dentro la extensión y el servicio. Necesita Linux con
systemd y cgroup v2; el programa no necesita nada más (Go 1.23 o más nuevo solo para compilarlo).
Compílalo para su procesador (`GOARCH=arm64` si es ARM). No funciona en Windows ni macOS.

## Cómo decide

| Qué | Regla |
| --- | --- |
| Reserva | 25 % de la RAM, entre 2 y 8 GB (máquinas de menos de 8 GB: como mucho 30 %) |
| Memoria libre | la disponible + lo que se ganaría comprimiendo en el zram libre. El swap en disco no cuenta |
| Subagentes (en toda la máquina) | los que corren + los que caben, entre 1 y el menor de `max_agents` y la mitad de los núcleos. Un subagente es un `pi` cuyo padre directo es otro `pi` |
| Frenos | presión de memoria, disco o CPU; CPU a 90 °C; batería bajo 15 % sin cargador. El primero siempre entra si queda 8 % de RAM |
| Pesados a la vez | según memoria y núcleos, de 1 a 4. Sin ninguno en marcha, siempre se puede |
| Qué es pesado | suites completas y builds, también dentro de `docker run`, `exec` y `compose run`. Nombrarlos (`echo`, `grep`, `command -v`, `--help`) no cuenta |
| Trabajos largos | dejan de ocupar turno a los 30 min; los que no terminan solos (`compose up` sin `-d`, `--watch`) a los 5 min |
| Techo de los agentes | RAM − reserva − zram − sistema y Docker, entre 40 % y 85 %. Frena, nunca mata. Al parar, la unidad recupera el `MemoryHigh` y el peso de CPU que tenía |

Si el agente no puede empezar algo, la extensión reintenta durante 20 s (`AFORO_WAIT_MS`, en ms; con
0 no espera) y luego lo rechaza con el motivo. Si lo único que estorba es otra llamada del mismo mensaje, lo rechaza al instante y pide
lanzarlas una tras otra. Al terminar un comando pesado, su turno queda libre en el acto.
Si `aforo` falta, falla, tarda más de 3 s o no puede anotar el permiso en 1 s, **deja pasar**; la
extensión avisa una vez por sesión cuando `aforo` no responde.

El servicio duerme hasta que el kernel avisa de presión de memoria, o 30 s. No escribe en disco: solo
anota en `$XDG_RUNTIME_DIR/aforo` (en memoria) lo que la unidad tenía antes, para devolverlo aunque
el servicio muera. `aforo servicio --soltar` lo devuelve a mano y sale con 1 si no puede.
`aforo estado` muestra cuánta memoria y CPU gasta él mismo.

## Ajustes

`~/.config/aforo/config.json`, todo opcional:

```json
{
  "max_agents": 8,
  "reserve_mb": 4096,
  "heavy_slots": 1,
  "extra_heavy_patterns": ["make( -j\\d+)? release"],
  "agent_unit": "gentle-shell-server.service",
  "process_names": ["pi"]
}
```

Cada patrón se compara con el comienzo de cada orden. Un valor no válido se ignora con un aviso.
Después de cambiar `max_agents`, vuelve a correr `aforo instalar`.

## Desinstalar

```sh
aforo desinstalar
```

Quita el programa, el servicio y la extensión, y devuelve `max_concurrency` a como estaba (si no lo
cambiaste tú después). Si algo falla, el programa se queda para volver a correrlo. Sin gestor de
servicios del usuario (nada que detener) termina igual. Si su registro
(`~/.local/state/aforo/install.json`) está dañado, ni `instalar` ni `desinstalar` cambian nada.

## Lo que no resuelve

- Un **driver de wifi defectuoso** (u otro fallo del kernel) puede colgar la máquina igual.
- No frena lo que ya está corriendo: solo decide qué empieza, y pone el techo de memoria.
- Lo que lances tú en una terminal no pide permiso; solo se cuenta.
- La extensión solo mira los primeros 16 KB de una orden.

## Probar

```sh
go test ./...
```

Usa máquinas falsas y carpetas temporales: no toca tu HOME, systemd ni Docker.
Las pruebas de la extensión necesitan `node` 22.18 o más nuevo.
