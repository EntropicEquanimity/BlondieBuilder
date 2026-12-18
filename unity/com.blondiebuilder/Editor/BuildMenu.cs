using System.IO;
using System.Linq;
using System.Text;
using UnityEditor;
using UnityEngine;

namespace BlondieBuilder.Editor
{
    /// <summary>Editor menu items, so a build can be tried by hand the same way BlondieBuilder runs it.</summary>
    static class BuildMenu
    {
        const string Root = "Tools/BlondieBuilder/";

        [MenuItem(Root + "Build Now (Windows, Development)", priority = 1)]
        static void BuildWindows() => BuildInteractive("windows", "development");

        [MenuItem(Root + "Compile Check (Active Target)", priority = 2)]
        static void CompileActive() => BuildInteractive(ActiveTargetId(), "compile");

        [MenuItem(Root + "Validate Project", priority = 20)]
        static void Validate()
        {
            var report = new StringBuilder();
            bool ok = true;
            var scenes = EditorBuildSettings.scenes;
            if (!scenes.Any(s => s.enabled))
            {
                ok = false;
                report.AppendLine("✕ No scenes are enabled in Build Settings.");
            }
            foreach (var s in scenes.Where(s => s.enabled && !File.Exists(s.path)))
            {
                ok = false;
                report.AppendLine($"✕ Scene in Build Settings is missing: {s.path}");
            }
            foreach (var (id, t) in BuildCli.Targets)
            {
                bool supported = BuildPipeline.IsBuildTargetSupported(t.Group, t.Target);
                report.AppendLine($"{(supported ? "✓" : "–")} {id} build support {(supported ? "installed" : "not installed")}");
            }
            if (ok) report.Insert(0, "✓ Scenes are set up.\n");
            report.AppendLine();
            report.AppendLine("BlondieBuilder calls BlondieBuilder.Editor.BuildCli.Run; this project is ready for it" + (ok ? "." : " once the ✕ items are fixed."));
            Debug.Log("[BlondieBuilder] " + report);
            EditorUtility.DisplayDialog("BlondieBuilder", report.ToString(), "OK");
        }

        static void BuildInteractive(string target, string kind)
        {
            var request = new BuildRequest
            {
                Target = target,
                Kind = kind,
                OutDir = Path.Combine("Builds", "BlondieBuilder", target),
                JobId = "editor",
            };
            var result = BuildCli.Build(request);
            BuildCli.WriteResult(Path.Combine("Builds", "BlondieBuilder", $"result-{target}.json"), result);
            string msg = result.success
                ? $"{target} {kind} build succeeded in {result.durationSec:0}s ({result.sizeBytes / (1024f * 1024f):0.0} MB)."
                : $"{target} {kind} build failed:\n" + string.Join("\n", result.errors.Take(5));
            EditorUtility.DisplayDialog("BlondieBuilder", msg, "OK");
        }

        static string ActiveTargetId()
        {
            var active = EditorUserBuildSettings.activeBuildTarget;
            foreach (var (id, t) in BuildCli.Targets)
                if (t.Target == active) return id;
            return "windows";
        }
    }
}
