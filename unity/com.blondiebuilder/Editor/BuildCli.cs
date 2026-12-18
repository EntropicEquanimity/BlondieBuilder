using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.IO;
using System.Linq;
using UnityEditor;
using UnityEditor.Build.Player;
using UnityEditor.Build.Profile;
using UnityEditor.Build.Reporting;
using UnityEngine;
using Debug = UnityEngine.Debug;

namespace BlondieBuilder.Editor
{
    /// <summary>
    /// The one entry point BlondieBuilder calls in batch mode:
    /// <c>Unity -batchmode -quit -projectPath P -buildTarget Win64 -executeMethod BlondieBuilder.Editor.BuildCli.Run
    /// -bbTarget windows -bbKind release -bbOut OUT -bbResult result.json -bbJobId 3-12 [-bbProfile NAME]</c>.
    /// </summary>
    /// <remarks>
    /// It always writes the result JSON, even when the build fails or throws, then exits with 0 (success) or 1.
    /// Targets and kinds are engine-neutral names shared with every BlondieBuilder engine adapter
    /// (see docs/engine-contract.md in the BlondieBuilder repository).
    /// </remarks>
    public static class BuildCli
    {
        /// <summary>Version of the result JSON written by this package.</summary>
        public const int Schema = 1;

        /// <summary>Command-line entry point for -executeMethod.</summary>
        public static void Run()
        {
            var args = ParseArgs(Environment.GetCommandLineArgs());
            var request = new BuildRequest
            {
                Target = Get(args, "-bbTarget", "windows"),
                Kind = Get(args, "-bbKind", "development"),
                OutDir = Get(args, "-bbOut", Path.Combine("Builds", "BlondieBuilder")),
                Profile = Get(args, "-bbProfile", ""),
                JobId = Get(args, "-bbJobId", ""),
            };
            string resultPath = Get(args, "-bbResult", Path.Combine(request.OutDir, "blondiebuilder-result.json"));
            string custom = Get(args, "-bbCustom", "");
            var result = custom.Length > 0 ? BuildCustom(request, custom) : Build(request);
            WriteResult(resultPath, result);
            EditorApplication.Exit(result.success ? 0 : 1);
        }

        /// <summary>
        /// Launch 1 of a custom build: adds scripting defines to a platform and quits.
        /// <c>-executeMethod BlondieBuilder.Editor.BuildCli.SetDefines -bbTarget webgl -bbDefines "A;B" -bbResult result.json</c>.
        /// Changing defines recompiles the project, so the build itself runs in a second Unity launch.
        /// </summary>
        public static void SetDefines()
        {
            var args = ParseArgs(Environment.GetCommandLineArgs());
            string target = Get(args, "-bbTarget", "windows");
            var result = new BuildCliResult { schema = Schema, jobId = Get(args, "-bbJobId", ""), target = target, kind = "defines", version = PlayerSettings.bundleVersion };
            var watch = Stopwatch.StartNew();
            try
            {
                if (!Targets.TryGetValue(target, out var t))
                    throw new ArgumentException($"Unknown target '{target}'. Use one of: {string.Join(", ", Targets.Keys)}");
                var named = UnityEditor.Build.NamedBuildTarget.FromBuildTargetGroup(t.Group);
                var current = PlayerSettings.GetScriptingDefineSymbols(named)
                    .Split(new[] { ';' }, StringSplitOptions.RemoveEmptyEntries).Select(d => d.Trim()).ToList();
                bool changed = false;
                foreach (string define in Get(args, "-bbDefines", "").Split(new[] { ';' }, StringSplitOptions.RemoveEmptyEntries))
                {
                    string d = define.Trim();
                    if (d.Length == 0 || current.Contains(d)) continue;
                    current.Add(d);
                    changed = true;
                }
                if (changed)
                {
                    PlayerSettings.SetScriptingDefineSymbols(named, string.Join(";", current));
                    AssetDatabase.SaveAssets();
                }
                Debug.Log($"[BlondieBuilder] Scripting defines for {target}: {string.Join(";", current)}");
                result.success = true;
            }
            catch (Exception e)
            {
                result.success = false;
                result.errors.Add(e.Message);
                Debug.LogException(e);
            }
            result.durationSec = watch.Elapsed.TotalSeconds;
            WriteResult(Get(args, "-bbResult", Path.Combine("Builds", "BlondieBuilder", "defines-result.json")), result);
            EditorApplication.Exit(result.success ? 0 : 1);
        }

        /// <summary>
        /// Runs the project's own build marked <see cref="BlondieCustomBuildAttribute"/> with this name, for the
        /// request's target (a platform id) and kind. Never throws: problems end up in the result's errors.
        /// </summary>
        public static BuildCliResult BuildCustom(BuildRequest request, string name)
        {
            var result = new BuildCliResult
            {
                schema = Schema,
                jobId = request.JobId,
                target = request.Target,
                kind = request.Kind,
                version = PlayerSettings.bundleVersion,
                outputPath = request.OutDir,
            };
            var watch = Stopwatch.StartNew();
            var logged = new List<string>();
            void OnLog(string message, string stack, LogType type)
            {
                if ((type == LogType.Error || type == LogType.Exception) && logged.Count < 50)
                    logged.Add(message);
            }
            Application.logMessageReceived += OnLog;
            try
            {
                if (!Targets.TryGetValue(request.Target, out var t))
                    throw new ArgumentException($"Unknown target '{request.Target}'. Use one of: {string.Join(", ", Targets.Keys)}");
                var method = CustomBuilds.Find(name);
                if (method == null)
                {
                    string known = string.Join(", ", CustomBuilds.Names());
                    throw new ArgumentException($"No custom build '{name}' found. Builds marked [BlondieCustomBuild] in this project: {(known.Length > 0 ? known : "none")}. A build in an assembly with defineConstraints needs its define in the attribute's Defines.");
                }
                Directory.CreateDirectory(request.OutDir);
                var context = new CustomBuildContext { Target = t.Target, Kind = request.Kind, OutDir = request.OutDir, JobId = request.JobId };
                result.success = CustomBuilds.Invoke(method, context);
                foreach (var m in context.Errors)
                    if (result.errors.Count < 50) result.errors.Add(m);
                if (!result.success && result.errors.Count == 0)
                    result.errors.Add($"Custom build '{name}' reported failure");
            }
            catch (Exception e)
            {
                result.success = false;
                result.errors.Add(e.Message);
                Debug.LogException(e);
            }
            finally
            {
                Application.logMessageReceived -= OnLog;
            }
            if (!result.success)
            {
                foreach (var m in logged)
                    if (!result.errors.Contains(m) && result.errors.Count < 50)
                        result.errors.Add(m);
            }
            result.durationSec = watch.Elapsed.TotalSeconds;
            return result;
        }

        /// <summary>Builds one target and kind. Never throws: problems end up in the result's errors.</summary>
        public static BuildCliResult Build(BuildRequest request)
        {
            var result = new BuildCliResult
            {
                schema = Schema,
                jobId = request.JobId,
                target = request.Target,
                kind = request.Kind,
                version = PlayerSettings.bundleVersion,
            };
            var watch = Stopwatch.StartNew();
            var logged = new List<string>();
            void OnLog(string message, string stack, LogType type)
            {
                if ((type == LogType.Error || type == LogType.Exception) && logged.Count < 50)
                    logged.Add(message);
            }
            Application.logMessageReceived += OnLog;
            try
            {
                if (!Targets.TryGetValue(request.Target, out var t))
                    throw new ArgumentException($"Unknown target '{request.Target}'. Use one of: {string.Join(", ", Targets.Keys)}");
                if (request.Kind == "compile")
                    CompileCheck(t, request, result, logged);
                else
                    BuildPlayer(t, request, result);
            }
            catch (Exception e)
            {
                result.success = false;
                result.errors.Add(e.Message);
                Debug.LogException(e);
            }
            finally
            {
                Application.logMessageReceived -= OnLog;
            }
            if (!result.success)
            {
                foreach (var m in logged)
                    if (!result.errors.Contains(m) && result.errors.Count < 50)
                        result.errors.Add(m);
            }
            result.durationSec = watch.Elapsed.TotalSeconds;
            return result;
        }

        static void CompileCheck(TargetInfo t, BuildRequest request, BuildCliResult result, List<string> logged)
        {
            string temp = Path.Combine(Path.GetTempPath(), "BlondieBuilder-compile-" + Guid.NewGuid().ToString("N"));
            try
            {
                var settings = new ScriptCompilationSettings
                {
                    target = t.Target,
                    group = t.Group,
                    options = ScriptCompilationOptions.None,
                };
                var compiled = PlayerBuildInterface.CompilePlayerScripts(settings, temp);
                int assemblies = compiled.assemblies?.Count ?? 0;
                result.success = assemblies > 0 && logged.Count(l => l.Contains("error CS")) == 0;
                if (!result.success && assemblies == 0)
                    result.errors.Add("Player scripts did not compile for " + request.Target);
                Debug.Log($"[BlondieBuilder] Compile check for {request.Target}: {assemblies} assemblies, success={result.success}");
            }
            finally
            {
                try { Directory.Delete(temp, true); } catch { /* temp folder; ignore */ }
            }
        }

        static void BuildPlayer(TargetInfo t, BuildRequest request, BuildCliResult result)
        {
            BuildOptions options = request.Kind switch
            {
                "development" => BuildOptions.Development,
                "debug" => BuildOptions.Development | BuildOptions.AllowDebugging,
                "profiling" => BuildOptions.Development | BuildOptions.EnableDeepProfilingSupport,
                "release" => BuildOptions.None,
                _ => throw new ArgumentException($"Unknown build kind '{request.Kind}'. Use compile, development, debug, profiling or release."),
            };
            Directory.CreateDirectory(request.OutDir);
            string location = Location(t, request.OutDir);
            BuildReport report;
            if (!string.IsNullOrEmpty(request.Profile))
            {
                var profile = FindProfile(request.Profile);
                report = BuildPipeline.BuildPlayer(new BuildPlayerWithProfileOptions
                {
                    buildProfile = profile,
                    locationPathName = location,
                    options = options,
                });
            }
            else
            {
                string[] scenes = EditorBuildSettings.scenes.Where(s => s.enabled).Select(s => s.path).ToArray();
                if (scenes.Length == 0)
                    throw new InvalidOperationException("No scenes are enabled in Build Settings (File > Build Profiles > Scene List).");
                report = BuildPipeline.BuildPlayer(new BuildPlayerOptions
                {
                    scenes = scenes,
                    locationPathName = location,
                    target = t.Target,
                    targetGroup = t.Group,
                    options = options,
                });
            }
            var summary = report.summary;
            result.success = summary.result == UnityEditor.Build.Reporting.BuildResult.Succeeded;
            result.sizeBytes = (long)summary.totalSize;
            result.warnings = summary.totalWarnings;
            result.outputPath = summary.outputPath;
            foreach (var step in report.steps)
                foreach (var m in step.messages)
                    if ((m.type == LogType.Error || m.type == LogType.Exception) && result.errors.Count < 50)
                        result.errors.Add(m.content);
            if (!result.success && result.errors.Count == 0)
                result.errors.Add($"Build {summary.result}");
        }

        static BuildProfile FindProfile(string nameOrPath)
        {
            if (nameOrPath.EndsWith(".asset", StringComparison.OrdinalIgnoreCase))
            {
                var atPath = AssetDatabase.LoadAssetAtPath<BuildProfile>(nameOrPath);
                if (atPath != null) return atPath;
            }
            foreach (string guid in AssetDatabase.FindAssets("t:BuildProfile"))
            {
                string path = AssetDatabase.GUIDToAssetPath(guid);
                if (string.Equals(Path.GetFileNameWithoutExtension(path), nameOrPath, StringComparison.OrdinalIgnoreCase))
                    return AssetDatabase.LoadAssetAtPath<BuildProfile>(path);
            }
            throw new ArgumentException($"Build profile '{nameOrPath}' not found. Use its asset name or path.");
        }

        static string Location(TargetInfo t, string outDir)
        {
            string name = SafeName(PlayerSettings.productName);
            return t.Id switch
            {
                "windows" => Path.Combine(outDir, name + ".exe"),
                "linux" => Path.Combine(outDir, name + ".x86_64"),
                "macos" => Path.Combine(outDir, name + ".app"),
                "android" => Path.Combine(outDir, name + (EditorUserBuildSettings.buildAppBundle ? ".aab" : ".apk")),
                _ => outDir, // webgl and ios build into a folder
            };
        }

        static string SafeName(string s)
        {
            if (string.IsNullOrWhiteSpace(s)) return "Game";
            foreach (char c in Path.GetInvalidFileNameChars()) s = s.Replace(c, '_');
            return s.Trim();
        }

        /// <summary>Writes the result JSON (UTF-8, no BOM).</summary>
        public static void WriteResult(string path, BuildCliResult result)
        {
            string dir = Path.GetDirectoryName(Path.GetFullPath(path));
            if (!string.IsNullOrEmpty(dir)) Directory.CreateDirectory(dir);
            File.WriteAllText(path, JsonUtility.ToJson(result, true), new System.Text.UTF8Encoding(false));
        }

        static Dictionary<string, string> ParseArgs(string[] argv)
        {
            var d = new Dictionary<string, string>(StringComparer.OrdinalIgnoreCase);
            for (int i = 0; i < argv.Length; i++)
            {
                if (!argv[i].StartsWith("-bb", StringComparison.OrdinalIgnoreCase)) continue;
                d[argv[i]] = i + 1 < argv.Length && !argv[i + 1].StartsWith("-") ? argv[i + 1] : "true";
            }
            return d;
        }

        static string Get(Dictionary<string, string> d, string key, string def) =>
            d.TryGetValue(key, out var v) && !string.IsNullOrEmpty(v) ? v : def;

        internal readonly struct TargetInfo
        {
            public readonly string Id;
            public readonly BuildTarget Target;
            public readonly BuildTargetGroup Group;
            public TargetInfo(string id, BuildTarget target, BuildTargetGroup group) { Id = id; Target = target; Group = group; }
        }

        /// <summary>Engine-neutral target names and the Unity targets they map to.</summary>
        internal static readonly Dictionary<string, TargetInfo> Targets = new()
        {
            ["windows"] = new TargetInfo("windows", BuildTarget.StandaloneWindows64, BuildTargetGroup.Standalone),
            ["webgl"] = new TargetInfo("webgl", BuildTarget.WebGL, BuildTargetGroup.WebGL),
            ["linux"] = new TargetInfo("linux", BuildTarget.StandaloneLinux64, BuildTargetGroup.Standalone),
            ["macos"] = new TargetInfo("macos", BuildTarget.StandaloneOSX, BuildTargetGroup.Standalone),
            ["android"] = new TargetInfo("android", BuildTarget.Android, BuildTargetGroup.Android),
            ["ios"] = new TargetInfo("ios", BuildTarget.iOS, BuildTargetGroup.iOS),
        };
    }

    /// <summary>What to build.</summary>
    public sealed class BuildRequest
    {
        public string Target;
        public string Kind;
        public string OutDir;
        public string Profile;
        public string JobId;
    }

    /// <summary>The result JSON (schema 1). Field names are the contract; keep them stable.</summary>
    [Serializable]
    public sealed class BuildCliResult
    {
        public int schema;
        public string jobId;
        public string target;
        public string kind;
        public bool success;
        public double durationSec;
        public long sizeBytes;
        public int warnings;
        public List<string> errors = new();
        public string outputPath;
        /// <summary>The game's version (Player Settings → Version), so uploads can be labelled with it.</summary>
        public string version;
    }
}
