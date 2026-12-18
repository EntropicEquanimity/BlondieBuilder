# BlondieBuilder for Unity (`com.blondiebuilder`)

The Unity side of [BlondieBuilder](../../README.md). It gives every Unity project the same headless build entry point, so the BlondieBuilder service needs no per-game code. It works in any Unity 6 project and depends on no other package.

Tests need nothing from this package: BlondieBuilder runs them with Unity's own `-runTests`.

## Install

Package Manager > **+** > **Install package from git URL**:

```
https://github.com/EntropicEquanimity/BlondieBuilder.git?path=/unity/com.blondiebuilder
```

Then run **Tools > BlondieBuilder > Validate Project**.

## What it does

`BlondieBuilder.Editor.BuildCli.Run` is called with `-executeMethod` in batch mode:

| Argument | Meaning |
|---|---|
| `-bbTarget` | `windows`, `webgl`, `linux`, `macos`, `android` or `ios` |
| `-bbKind` | `compile` (scripts only), `development`, `debug` (script debugger), `profiling` (deep profiling) or `release` |
| `-bbOut` | Output folder |
| `-bbResult` | Where to write the result JSON |
| `-bbJobId` | Echoed into the result |
| `-bbProfile` | Optional Unity 6 build profile (asset name or path); without it the enabled scenes in Build Settings are built |

It always writes the result JSON, even on failure, and exits with 0 or 1. The JSON format is in the repository's `docs/engine-contract.md`.

## Custom builds

A project can declare a build of its own and BlondieBuilder offers it as the target `custom-<name>`, with no setup. Your Editor assembly must reference `BlondieBuilder.Editor`.

```csharp
using BlondieBuilder.Editor;

[BlondieCustomBuild("gamepix", Label = "GamePix (.gpx)", Platform = "webgl", Defines = "MY_GAMEPIX")]
public static bool Build(CustomBuildContext ctx)
{
    ctx.Log("Building for " + ctx.Target + " (" + ctx.Kind + ") into " + ctx.OutDir);
    // ... call your plugin, write into ctx.OutDir ...
    return true;
}
```

| Part | Meaning |
|---|---|
| `name` | Letters, digits, `-` and `_`. The target is `custom-` plus the name. |
| `Label` | Shown in the dashboard (default: the name). |
| `Platform` | `windows` (default), `webgl`, `linux`, `macos`, `android` or `ios`. |
| `Defines` | Scripting defines, separated by `;`, added to the platform before the build. For a method in an assembly with `defineConstraints`. |
| `CustomBuildContext` | `Target` (Unity build target), `Kind`, `OutDir`, `JobId`, and `Log(...)` / `Error(...)` with the `Logs` and `Errors` lists. |

The method is `static bool M(CustomBuildContext)` (return `true` on success) or `static void M(CustomBuildContext)` (throw to fail). BlondieBuilder finds the attribute by reading your `.cs` files, so write the arguments as plain string literals. It runs in up to two Unity launches: `BuildCli.SetDefines` (`-bbTarget`, `-bbDefines "A;B"`, `-bbResult`) adds the defines and exits, because changed defines recompile the project; then `BuildCli.Run -bbCustom <name>` runs your method and writes the usual result JSON.

## Menu

- **Tools > BlondieBuilder > Build Now (Windows, Development)**: the same build BlondieBuilder makes, into `Builds/BlondieBuilder/windows`.
- **Tools > BlondieBuilder > Compile Check (Active Target)**: compiles player scripts only.
- **Tools > BlondieBuilder > Validate Project**: checks the scene list and which build support modules are installed.
