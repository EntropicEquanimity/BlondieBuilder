# Changelog

## 0.3.0

- Custom builds: mark a static method `[BlondieCustomBuild("name", Label = "...", Platform = "webgl", Defines = "A;B")]` and BlondieBuilder offers it as the target `custom-name`. The method takes a `CustomBuildContext` (target, kind, output folder, job id, `Log` and `Error` helpers) and returns `bool` (or is `void` and throws on failure).
- `BuildCli.Run` takes `-bbCustom <name>` to run such a method and write the same result JSON.
- `BuildCli.SetDefines` (`-bbTarget`, `-bbDefines "A;B"`, `-bbResult`) adds scripting defines to a platform in its own Unity launch, because a changed define recompiles the project.

## 0.2.0

- The result JSON adds `version`: the game's Player Settings version, so uploads can be labelled with it.

## 0.1.0

- `BuildCli.Run`: headless builds for windows, webgl, linux, macos, android and ios, in five kinds (compile, development, debug, profiling, release), with an optional Unity 6 build profile; always writes a schema 1 result JSON.
- Menu items: Build Now, Compile Check, Validate Project.
