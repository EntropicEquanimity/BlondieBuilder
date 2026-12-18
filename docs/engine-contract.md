# Engine contract

The service talks to game engines only through the `engine.Engine` interface (`internal/engine/engine.go`). An engine adapter turns the service's engine-neutral requests into engine commands and turns the engine's output back into results. The core (pipeline, queue, dashboard, publishers) never contains engine-specific code.

## Engine-neutral names

**Targets:** `windows`, `webgl`, `linux`, `macos`, `android`, `ios`. An adapter lists the ones it supports in `Capabilities().Targets`, and marks browser-playable ones (`Playable`) so the dashboard can host them.

**Build kinds** (`engine.Kinds`):

| Kind | Meaning |
|---|---|
| `compile` | Compile the player code for a target; no player is produced. The fastest "does it still build" check. |
| `development` | Development player: debug symbols, development console. |
| `debug` | Development player a script debugger can attach to. |
| `profiling` | Development player with deep profiling support. |
| `release` | The optimised player you ship. |

**Test suites** are engine-defined (`Capabilities().Suites`): Unity has `editmode` and `playmode`. Engine-free .NET tests (`dotnet test`) are run by the core, not by adapters.

## What an adapter implements

| Method | Does |
|---|---|
| `Detect(dir)` | Recognise a project folder and report the engine version it needs. |
| `Test(ctx, job, req)` | Run one suite headless and return parsed results (`testresults.Run`). Return `Skipped` when there is nothing to run. |
| `Build(ctx, job, req)` | Build one target and kind into `req.OutDir`; return success, size, warnings and errors. |
| `PrepareWorkspace(job, sourceDir)` | Optional (`engine.WorkspacePreparer`). Fix up each fresh checkout before the steps and tests run, for things that only resolve from the project's own folder. `sourceDir` is that folder when the repository is local, else `""`. |

Optional too: `engine.Inspector` (find and check a project before cloning: `Marker` names the file that marks a project folder) and `engine.ProjectFinder` (for engines one marker file can't identify: it lists project folders from the repository's file list, reading files as it needs). Inspection collects every engine's projects; the one nearest the repository root is the default (engines in name order break ties), and asking for a folder picks that folder's project and engine.

Optional as well: `engine.CustomTargeter` (`CustomTargets(dir)`) lets an engine find builds a project declares itself and offer them as targets. Each such target has an id starting with `custom-` (`engine.CustomTargetPrefix`), so it never clashes with a built-in one, and is not `Playable`. The core lists them with `engine.TargetsFor` (built-in targets plus the custom ones read from the project folder: the registered local folder, else the last checkout; none when neither is known) wherever a target is chosen or checked: Configure, Build with parameters, destinations, agent tools. The adapter gets the custom id in `BuildRequest.Target` and looks the build up again in `Job.ProjectDir`. Entro and projects that declare nothing behave as before.

`Job.CacheDir` is the engine's own folder for the project, kept between jobs and removed with the project.

Adapters never start processes themselves: they pass an `engine.Command` to `job.Run`, which owns priority, killing the whole process tree on cancel or timeout, secret masking, logging and silence: every process gets `ENTRO_MUTE=1` (Entro skips its audio device), and on Windows the audio sessions of the job's process tree are muted a few times a second (Core Audio, per process, so the person's own programs keep their sound). If the engine writes its log to a file, set `Command.TailFile` and it is streamed live.

## Unity

- **Editor:** chosen from `ProjectSettings/ProjectVersion.txt`, looked up in Unity Hub's install folders and any folders under Settings. A project can pin an exact Editor with the engine setting `editorPath`.
- **Tests:** `Unity -batchmode [-nographics] -projectPath P -runTests -testPlatform EditMode|PlayMode -testResults R.xml -assemblyNames A;B -logFile L`. The adapter finds the project's own test assemblies (asmdefs under `Assets/` and `Packages/` that reference the Test Runner or NUnit), splits them into EditMode (Editor-only) and PlayMode, and applies the project's filter. Results are NUnit 3 XML. Nothing needs to be installed in the game.
- **Builds:** `Unity -batchmode -quit -nographics -projectPath P -buildTarget T -executeMethod BlondieBuilder.Editor.BuildCli.Run -bbTarget t -bbKind k -bbOut O -bbResult R.json -bbJobId id [-bbProfile p] -logFile L`. This needs the `com.blondiebuilder` package (`unity/com.blondiebuilder`).
- **Custom builds** (package 0.3.0): a static method `[BlondieCustomBuild("name", Label = "...", Platform = "webgl", Defines = "A;B")]` taking a `BlondieBuilder.Editor.CustomBuildContext` and returning `bool` (or `void`, throwing on failure) becomes the target `custom-name`. The attribute may be in an assembly that only exists while a define is on, so the adapter finds it by a text scan of the `.cs` files in `Assets`, embedded packages and local `file:` packages (comments ignored, named arguments in any order, string literals only), not by asking Unity. A build is up to two launches, each with its own log file:
  1. only when `Defines` is set: `Unity -batchmode -quit -nographics -projectPath P -executeMethod BlondieBuilder.Editor.BuildCli.SetDefines -bbTarget <platform> -bbDefines "A;B" -bbResult R.json -bbJobId id -logFile L`. It adds the defines that are missing to the platform's build target group, saves, and exits. Changing defines recompiles, so this cannot share a launch with the build.
  2. `Unity -batchmode -quit -nographics -projectPath P -buildTarget T -executeMethod BlondieBuilder.Editor.BuildCli.Run -bbTarget <platform> -bbKind k -bbOut O -bbResult R.json -bbJobId id -bbCustom name -logFile L`. `-bbCustom` runs the named method instead of the standard build, and the same result JSON is written (`outputPath` is `-bbOut`, `errors` are the context's errors, and the logged errors when it failed; `sizeBytes` is measured by the service from the output folder). An unknown name is an error in the result.

  Kind `compile` on a custom target is a normal compile check of its platform (one launch, no defines, the method does not run). `-bbProfile` is not passed to a custom build.
- **Before each Unity run:** stray C# compiler servers (`VBCSCompiler`) of the same Unity install are stopped. Unity shares one server per user and install over a named pipe, and a server started by a Unity in a restricted context (an agent's sandbox) can't read the workspace, so every compile through it fails with `error CS2011`. Servers owned by an open Editor or by another BlondieBuilder job are kept; servers BlondieBuilder's own Unity starts end with its job.
- **Local package links:** for a local repository, relative `file:` entries in `Packages/manifest.json` that point outside the repository are rewritten in the workspace to the same folders seen from the project's own folder (`PrepareWorkspace`).

## Entro

Entro is the C# engine (github.com/EntropicEquanimity/Entro). A project is a folder with a `.csproj` that imports `Entro.Game.targets`.

- **.NET SDK:** Entro needs a .NET 10 SDK. Found in the global setting `entro.dotnet`, else `DOTNET_ROOT`, `%USERPROFILE%\.dotnet`, Program Files and `PATH` (the first that has `sdk\10.*`). Every command gets `DOTNET_ROOT`, that folder first on `PATH`, and `ENTRO_ROOT`.
- **Entro checkout:** a project inside the Entro repository (its samples) builds against that checkout, the same commit. Any other project gets its own clone of Entro in `Job.CacheDir\entro`, updated each job: from the project setting `entroRepo`, else the global `entro.repo`, else the service's `ENTRO_ROOT`, else, for a local repository, an Entro checkout beside a folder above the project (as BlondieUtils looks for one); at `entroRef` (default `main`). Jobs never build in the Entro folder someone works in. Each job builds Entro's command line there (`src/Entro.Cli`, Debug, the path `Entro.Game.targets` runs) and runs `entro natives`.
- **BlondieUtils:** a game outside BlondieUtils that builds on it (a `Directory.Build.props` between the game and its repository root reads `BLONDIE_ROOT`, or the project sets `blondieRepo`) gets its own clone in `Job.CacheDir\blondie` the same way, and `BLONDIE_ROOT` pointing at it: from `blondieRepo`, else the global `blondie.repo`, else the service's `BLONDIE_ROOT`, else a `BlondieUtils` checkout beside a local repository; at `blondieRef` (default `main`). Games inside BlondieUtils use that checkout.
- **Tests (suite `tests`):** `entro test <solution> --results R [--tests "A;B"]`, on the solution nearest the project folder (walking up to the repository root), or the filter's `;`-separated paths relative to the repository root. Results are TRX (xunit v3's report). A non-zero exit with results means failing tests; without results, a build failure.
- **Builds:** `entro build <project> --target windows|web --configuration Debug|Release --output O --result R.json`: development is Debug, release is Release; compile is `dotnet build` of the game (assets included), with errors and warnings from MSBuild's file loggers. The result JSON has the fields below (no `jobId` or `kind`). A web build is published next door and its `wwwroot` moved into `OutDir`, so `index.html` is at the root as the dashboard and itch.io expect; it needs a browser with WebGPU.
- **Inspection** finds game projects by `.csproj` content and warns when no .NET 10 SDK is installed, or when the game is outside the Entro repository and nothing says where Entro comes from.

### Build result JSON (schema 1)

```json
{
  "schema": 1,
  "jobId": "3-12",
  "target": "windows",
  "kind": "release",
  "success": true,
  "durationSec": 412.5,
  "sizeBytes": 48211002,
  "warnings": 3,
  "errors": [],
  "outputPath": "D:/.../builds/3/12/windows/Game.exe",
  "version": "2.2.0"
}
```

Entro's `entro build --result` writes the same fields except `jobId` and `kind`; its `version` is the game project's `<Version>`.

`version` is the game's own version (Player Settings → Version), added in package 0.2.0; uploads are labelled with it (`{version}` in a destination's templates), and with `build-{number}-{commit}` when it is empty. An adapter for another engine reports it as `BuildOutcome.AppVersion`.

The package always writes this file, even when the build fails or throws, then exits with 0 or 1. Field names are the contract: add fields, never rename or remove them, and bump `schema` if their meaning changes.

## Adding an engine (for example Godot)

1. Add `internal/engine/godot` with a type that implements `engine.Engine`. Map targets to export presets, kinds to `--export-debug`/`--export-release` and options, and suites to the test framework the project uses (GUT, gdUnit4) with a results parser in `internal/testresults` if the format is new.
2. Register it in `cmd/blondiebuilder/main.go`: `engine.Register(godot.New())`.
3. The dashboard, pipeline, publishers and credentials work unchanged: forms are built from `Capabilities()`.
