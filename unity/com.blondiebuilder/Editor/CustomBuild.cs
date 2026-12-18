using System;
using System.Collections.Generic;
using System.Reflection;
using UnityEditor;

namespace BlondieBuilder.Editor
{
    /// <summary>
    /// Marks a static method as a build of this project that BlondieBuilder offers as a target named
    /// <c>custom-NAME</c>. Use it for builds the standard player build cannot make, for example one that calls a
    /// store plugin and produces an archive.
    /// </summary>
    /// <remarks>
    /// The method is <c>static bool Name(CustomBuildContext ctx)</c> (return true on success) or
    /// <c>static void Name(CustomBuildContext ctx)</c> (throw on failure). BlondieBuilder finds the attribute by
    /// reading the project's .cs files, so the method may live in an assembly that only exists while a scripting
    /// define is on: list that define in <see cref="Defines"/> and BlondieBuilder sets it before the build.
    /// Write the arguments as plain string literals so the text can be read: <c>[BlondieCustomBuild("gamepix",
    /// Label = "GamePix (.gpx)", Platform = "webgl", Defines = "MY_GAMEPIX")]</c>.
    /// </remarks>
    [AttributeUsage(AttributeTargets.Method, AllowMultiple = false, Inherited = false)]
    public sealed class BlondieCustomBuildAttribute : Attribute
    {
        /// <summary>Id of the build: letters, digits, "-" and "_". The target is <c>custom-</c> + Name.</summary>
        public string Name { get; }

        /// <summary>What the dashboard shows. Defaults to the name.</summary>
        public string Label { get; set; }

        /// <summary>The built-in target the build runs for: windows, webgl, linux, macos, android or ios. Defaults to windows.</summary>
        public string Platform { get; set; } = "windows";

        /// <summary>Scripting defines, separated by ";", that BlondieBuilder adds to the platform before the build runs.</summary>
        public string Defines { get; set; }

        public BlondieCustomBuildAttribute(string name) { Name = name; }
    }

    /// <summary>What a custom build method gets from BlondieBuilder.</summary>
    public sealed class CustomBuildContext
    {
        /// <summary>The Unity build target of the build's platform.</summary>
        public BuildTarget Target;

        /// <summary>The build kind: development, debug, profiling or release.</summary>
        public string Kind;

        /// <summary>Folder the build must write its output into. It exists when the method runs.</summary>
        public string OutDir;

        /// <summary>BlondieBuilder's job id.</summary>
        public string JobId;

        /// <summary>Messages the build wants kept with the result (shown by the Unity log as well).</summary>
        public readonly List<string> Logs = new();

        /// <summary>Errors of the build. They end up in the result's errors, and a build that returns true with errors still passes.</summary>
        public readonly List<string> Errors = new();

        /// <summary>Adds a message to <see cref="Logs"/> and the Unity log.</summary>
        public void Log(string message)
        {
            Logs.Add(message);
            UnityEngine.Debug.Log(message);
        }

        /// <summary>Adds an error to <see cref="Errors"/> and the Unity log.</summary>
        public void Error(string message)
        {
            Errors.Add(message);
            UnityEngine.Debug.LogError(message);
        }
    }

    static class CustomBuilds
    {
        /// <summary>Finds the method marked with this name (ignoring case), or null.</summary>
        internal static MethodInfo Find(string name)
        {
            foreach (var method in TypeCache.GetMethodsWithAttribute<BlondieCustomBuildAttribute>())
            {
                var attribute = method.GetCustomAttribute<BlondieCustomBuildAttribute>();
                if (attribute != null && string.Equals(attribute.Name, name, StringComparison.OrdinalIgnoreCase))
                    return method;
            }
            return null;
        }

        internal static List<string> Names()
        {
            var names = new List<string>();
            foreach (var method in TypeCache.GetMethodsWithAttribute<BlondieCustomBuildAttribute>())
            {
                var attribute = method.GetCustomAttribute<BlondieCustomBuildAttribute>();
                if (attribute != null) names.Add(attribute.Name);
            }
            return names;
        }

        /// <summary>Runs the method. Returns whether the build succeeded; throws when it cannot be run or it throws.</summary>
        internal static bool Invoke(MethodInfo method, CustomBuildContext context)
        {
            var parameters = method.GetParameters();
            if (!method.IsStatic || parameters.Length != 1 || parameters[0].ParameterType != typeof(CustomBuildContext)
                || (method.ReturnType != typeof(bool) && method.ReturnType != typeof(void)))
                throw new InvalidOperationException(
                    $"{method.DeclaringType?.FullName}.{method.Name} must be 'static bool {method.Name}(CustomBuildContext ctx)' or 'static void {method.Name}(CustomBuildContext ctx)'.");
            object returned;
            try
            {
                returned = method.Invoke(null, new object[] { context });
            }
            catch (TargetInvocationException e) when (e.InnerException != null)
            {
                throw e.InnerException;
            }
            return method.ReturnType == typeof(bool) ? (bool)returned : context.Errors.Count == 0;
        }
    }
}
