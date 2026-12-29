# aforo

Cuánto trabajo aguanta esta laptop **ahora mismo** cuando corren muchos agentes de código
(Gentle Shell / pi). Ningún límite está escrito para una máquina en particular: todo sale de la
RAM, los núcleos y el estado del momento, así que sirve igual tras ampliar la RAM o en otra laptop.

- **Reserva** memoria para el sistema y el escritorio.
- **Subagentes**: deja empezar otro solo si cabe. Si no, el agente espera o sigue con otra cosa.
- **Comandos pesados** (suites de tests completas, builds): entra otro si lo que gastan los que ya
  corren deja sitio.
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
| Frenos | presión de memoria, disco o CPU; escritura en el swap de disco de más de 10 MB/s; CPU a 90 °C; batería bajo 15 % sin cargador. El primero siempre entra si queda 8 % de RAM |
| Pesados a la vez | por lo que gastan de verdad; ver abajo. Sin ninguno en marcha, siempre se puede |
| Qué es pesado | suites completas y builds, también dentro de `docker run`, `exec` y `compose run`. Nombrarlos (`echo`, `grep`, `command -v`, `--help`) no cuenta |
| Trabajos largos | dejan de ocupar turno a los 30 min; los que no terminan solos (`compose up` sin `-d`, `--watch`) a los 5 min |
| Techo de los agentes | RAM − reserva − zram − sistema y Docker, entre 40 % y 85 %. Frena, nunca mata. Al parar, la unidad recupera el `MemoryHigh` y el peso de CPU que tenía |

### Turnos de los comandos pesados

Sin ningún comando pesado en marcha ni aprobado, siempre entra. Otro más entra solo si se cumple todo:

1. No hay ningún permiso esperando a empezar, y cada trabajo en marcha lleva al menos 10 s (antes no
   se sabe lo que gasta).
2. Hay menos en marcha que la cuarta parte de los núcleos (mínimo 1, máximo 4).
3. Memoria: lo libre efectivo menos la reserva alcanza para otro, calculado como 1,2 veces el mayor de
   los que corren, y 2 GB como mínimo.
4. CPU: los núcleos que usan ahora más otro tanto para el nuevo (mínimo 2) no pasan de los que hay.
5. No hay ningún freno (presión de memoria, disco o CPU, temperatura, batería).

El rechazo dice qué condición falta, con su número. La CPU se mide con dos lecturas separadas 0,1 s, y
solo cuando hay otro en marcha y lo demás se cumple. La memoria de un trabajo es la de su árbol de
procesos; la de un contenedor, la de su cgroup. `aforo` muestra, por cada trabajo en marcha, su nombre
corto (sin argumentos), memoria y núcleos. Con `heavy_slots` en la configuración vuelve el cupo fijo:
ese número a la vez, sin mirar el costo.

### Lo que aprende

No hay que lanzar nada de forma especial. Mientras corren comandos pesados aprobados, el servicio los
mide: pronto al empezar (a los 2, 4, 8 y 16 s; quien aprueba lo despierta) y luego cada 30 s. Las
muestras tempranas tienen un tope de CPU: con muchos comandos cortos seguidos se saltan. Una
línea de varios pasos se anota cuando acaba su llamada. Al terminar cada uno anota una línea: nombre corto (`cargo test`, `npm run build`),
una huella de la carpeta del proyecto, cuánto duró, su pico de memoria y los núcleos. Nunca la orden,
sus argumentos ni rutas. Guarda 500 líneas como mucho en `~/.local/state/aforo/history.jsonl`.

Para el mismo comando en el mismo proyecto calcula lo más alto de las últimas 5 veces más un 20 %
(nunca menos de 0,5 GB y 1 núcleo) y usa eso en los puntos 3 y 4. Un trabajo conocido que acaba de
empezar cuenta como lo que se calcula que gastará, sin esperar 10 s. `aforo aprendido` lo lista.
Una medida de menos de 3 muestras pudo perderse el pico: sube la estimación si es más alta, pero
nunca la baja de lo que vale un comando desconocido (así, lo que dura menos de unos 8 s).

### Quién espera

- **Comandos pesados**: empiezan en el orden en que pidieron. Quien espera conserva su sitio mientras
  vuelve a preguntar (cada 6 s como mucho); si se rinde lo devuelve, y si deja de preguntar, en 10 s
  lo pierde. Sin nada en marcha no se frena a nadie.
- **Subagentes**: si otro chat espera cupo, el chat que ya tiene su parte (el límite repartido entre los
  chats que tienen o piden) le deja el siguiente. Un chat es un `pi` con los `pi` que cuelgan de él.

Si el agente no puede empezar algo, la extensión reintenta durante 20 s (`AFORO_WAIT_MS`, en ms; con
0 no espera) y luego lo rechaza con el motivo. Si lo único que estorba es otra llamada del mismo mensaje, lo rechaza al instante y pide
lanzarlas una tras otra. Al terminar un comando pesado, su turno queda libre en el acto.
Si `aforo` falta, falla, tarda más de 3 s o no puede anotar el permiso en 1 s, **deja pasar**; la
extensión avisa una vez por sesión cuando `aforo` no responde.

El swap de disco lleno no frena; escribir en él sin parar, sí. El ritmo sale de `pswpout` menos lo que
se escribió en zram, comparado con una lectura de hace entre 2 s y 2 min que dejan el servicio y cada
pregunta: nadie espera por ella. Sin esos contadores, no frena.

El servicio duerme hasta que el kernel avisa de presión de memoria, o 30 s. No escribe en disco: solo
anota en `$XDG_RUNTIME_DIR/aforo` (en memoria) lo que la unidad tenía antes, para devolverlo aunque
el servicio muera. `aforo servicio --soltar` lo devuelve a mano y sale con 1 si no puede. Si ese
registro está dañado o no se puede leer, no cambia nada y `aforo` lo muestra; uno dañado se borra
después de revisar los límites de la unidad.
`aforo estado` muestra cuánta memoria y CPU gasta él mismo.

## Ajustes

`~/.config/aforo/config.json`, todo opcional:

```json
{
  "max_agents": 8,
  "reserve_mb": 4096,
  "heavy_slots": 2,
  "extra_heavy_patterns": ["make( -j\\d+)? release"],
  "agent_unit": "gentle-shell-server.service",
  "process_names": ["pi"]
}
```

`heavy_slots` es opcional: fija el cupo de comandos pesados en vez de decidirlo por el costo.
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
- Un trabajo que encarga su esfuerzo a un proceso aparte (el demonio de Gradle, `sccache`) parece más
  barato de lo que es. Los frenos de presión siguen valiendo.
- La medida de CPU es de 0,1 s: un trabajo en una pausa puede volver a apretar justo después.

## Probar

```sh
go test ./...
```

Usa máquinas falsas y carpetas temporales: no toca tu HOME, systemd ni Docker.
Las pruebas de la extensión necesitan `node` 22.18 o más nuevo.
