# BlondieBuilder

## Case study: letting AI agents build games, cheaply and under control

I wanted AI coding agents to test, build and publish my games. Two things got in the way. Engine logs are huge, so an agent that reads them spends its budget on noise. And an agent that can upload or delete on its own can do damage. BlondieBuilder is my answer to both: a local build service written in **Go**, with a web dashboard, an MCP server, and a small **Unity C# package** for the builds themselves.

### Spending fewer tokens

| Design choice | What the agent gets |
|---|---|
| **Digests, not logs** | One compact JSON object per job: stage states, test counts, up to 20 failing tests (3-line message, file and line), and up to 25 distinct compiler errors parsed from the log. |
| **One call to wait** | `start_build` with `wait: true`, or `wait_for_job`, blocks until the job ends. No polling turns. |
| **Log slices on request** | `get_log` returns error lines, the tail, or matching lines, optionally for one stage: 40 lines by default, 400 at most. |
| **Re-run only what failed** | `rerun_failed_tests` runs the failed tests on the same commit, without building. |

**Measured on my own job history,** 2026-12-02 to 2026-12-16: 164 finished jobs, 161 of them with a log still on disk.

| Outcome | Jobs | Raw log (median / p90 / max) | Digest (median / p90 / max) | Median raw ÷ digest |
|---|---|---|---|---|
| All | 161 | 208.6 KB / 12.6 MB / 20.7 MB | 660 B / 2.2 KB / 7.6 KB | 314× |
| Succeeded | 112 | 198.0 KB / 925.8 KB / 13.6 MB | 604 B / 782 B / 1.1 KB | 329× |
| Failed or unstable | 46 | 264.7 KB / 19.9 MB / 20.7 MB | 1.1 KB / 6.4 KB / 7.6 KB | 239× |
| Cancelled | 3 | 735.5 KB / 778.9 KB / 778.9 KB | 1.1 KB / 2.6 KB / 2.6 KB | 301× |

So the typical digest is under 1 KB, but not all are small: 19 of the 161 are over 1.5 KB, and the largest is 7.6 KB.

These are sizes in bytes, not token counts, and they compare a digest with reading the whole log. They leave out any `get_log` calls an agent made afterwards. Digests were recomputed from the stored jobs with the current code. Get the numbers from your own history with `go run ./tools/stats` (read-only, totals only, no project names or paths).

### Keeping control of the agent

- **MCP tools.** 18 tools: add and list projects, start, wait for, cancel and re-run jobs, read logs, list builds, templates and test history, run automations, check the PC's load, and ask a person for approval. Agents without MCP get the same operations from a command line.
- **Approval inbox.** An agent has no tool that uploads or deletes a build directly. `publish_build` and `delete_build` file a request, and nothing happens until a person approves it in the dashboard, with an optional note back to the agent. Two things happen without a request because a person set them up in advance: a destination set to **Auto** uploads every build it accepts (release builds, unless set otherwise), including one an agent started, unless that run turned auto publishing off, and builds beyond the **keep count** are pruned.
- **Take control.** One button makes a project read-only for agents and can cancel their queued and running jobs. They can still read status and logs, and ask for the project back.
- **Activity log by actor.** Each job and action records who did it: a named agent, an automation or a person.

**This is a guard rail, not a security boundary.** The dashboard's approve and reject buttons accept only same-origin browser form posts, so an agent that sticks to its tools cannot approve its own request. Any program running as you on the PC could forge that header.

Who started the 164 jobs in that history:

| Started by | Jobs | Share |
|---|---|---|
| Agents (including the command line) | 149 | 90.9% |
| Automations | 0 | 0% |
| Auto publishes | 0 | 0% |
| People | 15 | 9.1% |

Approvals, 2026-12-03 to 2026-12-18: 31 requested, 31 granted, 0 rejected, 0 pending. That is one publish and 30 build deletions, the deletions all from a single clean-up I asked an agent to file, so these figures show the inbox in use rather than how often it stops something.

### Handling secrets

- **Encrypted at rest.** Credentials are encrypted with Windows DPAPI under your account, plus a random per-install salt. The dashboard can replace or delete a value but never shows it.
- **Passed narrowly.** A build receives only the credentials its project or run names, as environment variables.
- **Masked in logs.** [`internal/logmask`](internal/logmask/logmask.go) replaces those values in job logs and update messages, including a value split across two writes. It matches the exact text, so it will not catch a secret a script has re-encoded.
- **Agent keys as hashes.** The database keeps only a SHA-256 hash of each key, and a key is shown once. The exception is the command line's own key, which must be readable to be used: it sits in `cli.key` in your data folder.

---

## Step-by-step guide

BlondieBuilder is a program that runs on your own Windows PC and **tests and builds your Unity games for you** (and games made with Entro, the C# engine: see [section 5b](#5b-entro-games)). You press one button (or an AI agent asks it to), and it:

1. downloads the latest version of your game's code,
2. runs your game's automated tests, without opening Unity on screen,
3. builds the game (for example a Windows `.exe` or a WebGL version that plays in a browser),
4. and, if you want, uploads the result to itch.io, or tells you it's ready so you can upload it yourself.

You control it from a web page on your PC, called the **dashboard**. Nothing is put on the internet; only you can open it.

It was made first for **AI agents** (like Claude Code): they can start builds and read the results in a short, tidy form, which saves them a lot of effort. You can always watch what they do, stop them, or take over.

> **New to all this?** Follow the steps below in order. Every command is something you copy and paste. Words in *italics* are explained in the [little dictionary](#little-dictionary) at the end.

---

## Contents

1. [What you need first](#1-what-you-need-first)
2. [Install BlondieBuilder](#2-install-blondiebuilder)
3. [Start it and open the dashboard](#3-start-it-and-open-the-dashboard)
4. [Add your game](#4-add-your-game)
5. [Get your game ready for builds](#5-get-your-game-ready-for-builds)
   - [5b. Entro games](#5b-entro-games)
6. [Run your first build](#6-run-your-first-build)
7. [Get the finished game](#7-get-the-finished-game)
8. [Upload to itch.io (optional)](#8-upload-to-itchio-optional)
9. [More ways to build](#9-more-ways-to-build)
10. [Let an AI agent use it](#10-let-an-ai-agent-use-it)
11. [Stop, restart, start with Windows, update](#11-stop-restart-start-with-windows-update)
12. [Something went wrong?](#12-something-went-wrong)
13. [Little dictionary](#little-dictionary)
14. [For developers](#for-developers)

---

## 1. What you need first

| You need | Why | How to get it |
|---|---|---|
| A Windows 10 or 11 PC | BlondieBuilder runs on Windows | – |
| **Unity Hub** with the **Unity version your game uses** | BlondieBuilder uses Unity to test and build | Download Unity Hub from [unity.com/download](https://unity.com/download). In Unity Hub, sign in, open **Installs → Install Editor**, and pick the same version your game uses. Tick **WebGL Build Support** too if you want browser builds. |
| Your game's code in a *Git repository* | BlondieBuilder downloads your game from there | Usually your game is on GitHub already. If it is only a folder on your PC, that folder must be a Git repository. |
| For **Entro** games: the **.NET 10 SDK**, and **Node.js** if the game has forma models | Entro games are .NET programs; forma models are made by a Node tool | The SDK from [dot.net](https://dot.net) (any folder: BlondieBuilder also looks in `%USERPROFILE%\.dotnet`), Node.js from [nodejs.org](https://nodejs.org) |

**Not sure which Unity version your game uses?** Open Unity Hub → **Projects**; the version is shown next to your game. (BlondieBuilder will also tell you when you add the game.)

---

## 2. Install BlondieBuilder

You'll type a few commands into **PowerShell**, the Windows command window.

**How to open PowerShell:** press the **Windows key**, type `PowerShell`, and click **Windows PowerShell**. A blue or black window appears. To run a command, copy it from here, right-click in the PowerShell window to paste it, then press **Enter**.

**Step 2.1. Install the two tools BlondieBuilder needs** (Git, to download code, and Go, to make the program). Paste each line and press Enter. If Windows asks "Do you want to allow this app to make changes?", click **Yes**.

```powershell
winget install --id Git.Git -e --accept-package-agreements --accept-source-agreements
```

```powershell
winget install --id GoLang.Go -e --accept-package-agreements --accept-source-agreements
```

**Step 2.2. Close PowerShell and open it again.** This lets it find the tools you just installed.

**Step 2.3. Download BlondieBuilder** into your Documents folder:

```powershell
cd $HOME\Documents; git clone https://github.com/EntropicEquanimity/BlondieBuilder.git
```

**Step 2.4. Make the program** (this takes about a minute the first time):

```powershell
cd $HOME\Documents\BlondieBuilder; go build -o bin\blondiebuilder.exe .\cmd\blondiebuilder
```

When it finishes without an error, the program is at `Documents\BlondieBuilder\bin\blondiebuilder.exe`.

---

## 3. Start it and open the dashboard

Run this once:

```powershell
& "$HOME\Documents\BlondieBuilder\bin\blondiebuilder.exe" install
```

It does three things:

- puts a **BlondieBuilder** icon on your desktop (the blonde hair);
- makes BlondieBuilder start by itself, with no window, every time you sign in to Windows;
- starts it now and opens the dashboard in your web browser at **<http://127.0.0.1:7420>**.

From now on, **double-click the BlondieBuilder icon on your desktop** whenever you want the dashboard. If BlondieBuilder isn't running, the icon starts it first. You can close the PowerShell window.

> Rather not have it start with Windows? Run the program without `install` instead: `& "$HOME\Documents\BlondieBuilder\bin\blondiebuilder.exe"`. It runs only while that PowerShell window stays open. To undo `install`, see [section 11](#11-stop-restart-start-with-windows-update).

**A quick tour of the dashboard** (the menu on the left):

| Menu item | What it's for |
|---|---|
| **Dashboard** | All your games, whether their last build worked, and a **Build** button for each |
| **New project** | Add a game |
| **Credentials** | Passwords and keys BlondieBuilder may use (stored encrypted, never shown again) |
| **Automations** | Builds or tasks that run by themselves, for example every night |
| **Approvals** | Things an AI agent asked to do that need your OK |
| **Agents** | Connect AI agents |
| **Activity** | Everything that happened, and who did it |
| **Settings** | Where Unity is installed, notifications, and other options |

At the top right you can switch the language (**English / 繁體中文**) and between light and dark colours.

---

## 4. Add your game

1. Click **New project** in the left menu.
2. Fill in:
   - **Name:** any name, for example `My Game`.
   - **Engine:** leave it on **Unity**.
   - **Repository:** where your game's code lives. On GitHub, open your game's page, click the green **Code** button and copy the address that ends in `.git` (for example `https://github.com/you/my-game.git`). If the code is only on your PC, type the folder path instead, for example `D:\Games\MyGame`.
   - **Branch:** usually `main`. (If unsure, leave it.)
   - **Project folder:** **leave it empty.** BlondieBuilder looks inside your repository and finds the Unity project by itself.
   - **GitHub token:** leave it on **None** if your repository is public, or if this PC is already signed in to GitHub. (For a private repository on another PC, see [section 12](#12-something-went-wrong).)
3. Under **Tests**, leave **EditMode** and **PlayMode** ticked to run your game's tests before each build. If your game has no tests, that's fine: BlondieBuilder simply skips them.
4. Under **Build**, choose the **Default build kind** (start with **Development**) and tick the **Targets** you want, for example **Windows**.
5. Click **Create project**.

At the top of the page a green message says what it found, for example *"Found the project: Unity 6000.6.3f1 · Game"*. An orange message tells you if something is missing, like the Unity version not being installed yet, or the package from the next step.

> BlondieBuilder makes **its own copy** of your game to work in. It never touches the copy you have open in Unity, so you can keep working while it builds.

> If your game uses packages from another folder on your PC (in `Packages/manifest.json`, an entry like `"file:../../../MyLibrary/Packages/com.me.lib"`), and its repository is a folder on this PC, BlondieBuilder points those entries at the same folders in its copy, so they are found. It builds with what is in those folders right now, unsaved changes included. For a repository on GitHub it can't know where those folders are: use full paths in the manifest, or add a **Before tests** step that rewrites them.

---

## 5. Get your game ready for builds

To **test** your game, BlondieBuilder needs nothing in it. To **build** it, your game needs one small package. You add it once:

1. Open your game in Unity.
2. Click **Window → Package Management → Package Manager** (in older versions: **Window → Package Manager**).
3. Click the **+** button at the top left and choose **Install package from git URL…**.
4. Paste this and click **Install**:

   ```
   https://github.com/EntropicEquanimity/BlondieBuilder.git?path=/unity/com.blondiebuilder
   ```

5. In Unity's top menu, click **Tools → BlondieBuilder → Validate Project**. It checks that your scenes are set up and shows which build types your Unity can make. Fix anything with a ✕.
6. **Save and upload this change** (commit and push it) the way you normally do, for example with GitHub Desktop. BlondieBuilder builds what is in your repository, so it only sees the package once it's pushed.

---

## 5b. Entro games

Entro games need nothing extra in them: BlondieBuilder uses Entro's own `entro` command line. Add the game as in section 4: leave **Project folder** empty, and BlondieBuilder finds it (a `.csproj` that imports `Entro.Game.targets`) and picks the **Entro** engine. In a repository that also holds a Unity project, the project nearest the top is found first; type the Entro game's folder (for example `Entro/Samples/CityBuilderSlice`) to pick it instead.

- **Tests** run the solution nearest the game folder (`.slnx` or `.sln`) with `entro test`. To run others, put their paths, relative to the repository, in the test filter, separated by `;`.
- **Targets:** **Windows**, and **Web (WebGPU)**, which plays in the dashboard in a browser with WebGPU (current Chrome or Edge).
- **Which Entro it builds against:** a game inside the Entro repository uses that same commit. Any other game gets its own copy of Entro, updated before each run, so a run never touches the Entro folder you work in, nor your unsaved changes there. It comes from the project's `entroRepo` engine setting (a Git URL or a folder; `entroRef` picks the branch, `main` if empty), else **Settings → Entro repository**, else an `Entro` folder next to the game's own folder on this PC (`C:\GameDev\Entro` beside `C:\GameDev\BlondieUtils`).
- **Games that also build on BlondieUtils** (their `Directory.Build.props` reads `BLONDIE_ROOT`, as Amateur Town's does) get their own copy of BlondieUtils the same way: from the project's `blondieRepo` setting (`blondieRef` for the branch), else **Settings → BlondieUtils repository**, else a `BlondieUtils` folder next to the game's folder on this PC.
- **The .NET SDK** is found by itself; if it's somewhere unusual, set **Settings → .NET SDK folder**.

---

## 6. Run your first build

1. Click **Dashboard** in the left menu.
2. Next to your game, click the blue **Build** button.

That's it. You're taken to the job's page, where you can watch it live:

- **Stages** shows each step: *Checkout* (downloading the code), *Test: EditMode*, *Test: PlayMode*, *Build: windows*. A green dot means it worked, red means it failed, blue is still running.
- **Console** is the full log. Tick **Errors only** to hide everything else, or click **First error** to jump straight to the problem.

**The first build takes longer** (often 5–20 minutes) because Unity has to import your whole project. Later builds are much faster.

**When it finishes:**

- ✅ **Success:** your build is ready; see the next section.
- ❌ **Failed:** look at **Tests → Failures**. Each failing test shows its message and the file and line where it failed. Fix it in your game, push the change, and press **Build** again. To check only the tests that failed, without building, press **Rerun failed tests**.

---

## 7. Get the finished game

On the job page (or your project's page), under **Builds**:

| Button | What it does |
|---|---|
| **Play** | WebGL builds only: plays the game right in your browser. It opens on the next port (7421), kept apart from the dashboard so the game can't act in it as you |
| **Zip** | Downloads the whole build as one `.zip` file, ready to send or upload |
| **Folder** | Opens the folder with the build on your PC |

BlondieBuilder keeps the last 10 builds for each target and deletes older ones. You can change that number in **Configure → Builds to keep per target**. Each target counts on its own: 5 keeps up to 5 WebGL builds and, separately, up to 5 Windows builds.

---

## 8. Upload to itch.io (optional)

You need itch.io's upload tool, **butler**, and an itch.io API key.

1. **Get butler:** download it from [itch.io/docs/butler](https://itch.io/docs/butler/), unzip it somewhere permanent (for example `C:\Tools\butler`), then in BlondieBuilder go to **Settings → butler path**, enter the full path to `butler.exe`, and click **Save settings**.
2. **Save your API key:** on itch.io go to **Settings → API keys** and create a key. In BlondieBuilder go to **Credentials**, choose the category **Itch.io butler key**, paste the key in **Value**, and click **Encrypt and save**. (It is encrypted and never shown again.)
3. **Add the destination:** open your project → **Configure** → scroll to **Publish destinations** → **Add: itch.io (butler)**. Fill in your **itch.io project** (the `yourname/your-game` part of your itch.io page address), pick your key, and choose a **Mode**:
   - **Ask:** a button appears on each finished build; click it to upload. *(Recommended.)*
   - **Auto:** uploads by itself after every successful build.
   - **Notify only:** never uploads; just tells you it's ready.
4. By default only **Release** builds are uploaded, so test builds never go out by accident.
5. itch.io labels each upload with your game's own version: in Unity, **Player Settings → Version** (needs the `com.blondiebuilder` package 0.2.0 or later). Without one, the label is `build-<job>-<commit>`. To change it, set **Version label** on the destination; `{version}`, `{number}` and `{commit}` are filled in.

Now each release build shows an **itch.io** button under **Builds**. Click it, confirm, done.

---

## 9. More ways to build

- **Build with parameters** (on your project's page) lets you change things for one run: a different branch, the build kind, which targets, whether to run tests, and which credentials to use. At the bottom you can **Save as build default** (what the Build button then does every time) or **Save as new template** (a named setup you can pick later with one click).
- **Your own builds (Unity):** a game can declare a build of its own in C# (a store archive made by a plugin, say) and BlondieBuilder offers it as a target with no setup. It needs the `com.blondiebuilder` package **0.3.0** or later, and your Editor assembly must reference `BlondieBuilder.Editor`. Mark a static method:

  ```csharp
  using BlondieBuilder.Editor;

  [BlondieCustomBuild("gamepix", Label = "GamePix (.gpx)", Platform = "webgl", Defines = "MY_GAMEPIX")]
  public static bool Build(CustomBuildContext ctx)
  {
      // write the output into ctx.OutDir; return true when it worked
  }
  ```

  The target shows up as **GamePix (.gpx)** (id `custom-gamepix`) next to Windows, WebGL and the others, in Configure, Build with parameters, publish destinations and for agents. `Platform` is one of the normal targets (default `windows`); `Defines` are scripting defines (`;` separated) the build needs, for example because its Editor assembly has `defineConstraints`. BlondieBuilder finds these methods by reading your `.cs` files in `Assets` and your local `file:` packages, so write the arguments as plain string literals. It looks at your registered local folder, or at the last checkout when the repository is remote. A custom build runs in up to two Unity launches, each with its own log: first one that adds the defines (changing them recompiles the project), then one that switches to the platform and runs your method. A method can also be `static void` (throw to fail). The kind is passed to your method in `ctx.Kind`; a **Compile check** of a custom target just compiles its platform, without the defines, and does not run your method. Custom builds are never playable in the dashboard.
- **Build kinds**, in plain words:

  | Kind | Use it when |
  |---|---|
  | **Compile check** | You only want to know "does my code still compile?" Fastest; makes no game. |
  | **Development** | Everyday testing builds, with debug info |
  | **Debug** | You want to attach a debugger to the running game |
  | **Profiling** | You're measuring performance |
  | **Release** | The version you give to players |

- **Automations** (left menu) run things by themselves. Click **New automation**, pick your game, choose **When** (for example **On a schedule** at `03:00`, or **On new commits** to build every time you push), choose **Does** (a build setup, or your own script), and click **Save automation**.
- **Notifications:** to get a Discord message when a build finishes:
  1. In Discord, open your channel's settings (**Edit channel → Integrations → Webhooks → New Webhook**) and click **Copy Webhook URL**. It looks like `https://discord.com/api/webhooks/1234567890/AbC…`. Only Discord webhooks work for now.
  2. Save that address in **Credentials** with the category **Webhook for updates**.
  3. Click **Send test message** next to it. A message should appear in the channel.
  4. Pick it in **Settings → Webhook for updates** (or per project in **Configure**).

  Every build then posts one message when it ends: ✅ passed, ⚠️ tests failed, or ❌ failed, with the test count, what was built, what is ready to upload, and a link to the job. Uploads post 🚀 when they finish. Want only bad news? Untick **Settings → Also post builds that pass**.
- **See what is using your PC:** open **Resources** in the left menu. It shows your PC's free memory and CPU, how much BlondieBuilder itself uses, every process each running build holds (Unity, its compilers, the package manager…), and the stages of the past week that needed the most memory. Each stage on a job's page also shows its peak memory and CPU time; hover it to see the biggest processes. The line under **Executors** in the left menu always shows the free memory and CPU.
- **Several builds at once:** by default one build or test run happens at a time, because each Unity run needs a few GB of memory. **Settings → Builds at the same time** allows up to 4. Two runs of the same game never happen together (they share one copy of it), and an extra build waits until the PC has the free memory set there (4 GB by default).

---

## 10. Let an AI agent use it

1. Click **Agents** in the left menu, type a name (for example `claude-code`), and click **Create key**.
2. The page shows a command. If you use Claude Code, copy that command into PowerShell and press Enter. (For other AI tools, use the settings snippet shown below it.) The key is shown only once.

Now the agent can add games, start builds, wait for results and read exactly which test failed and where, using far less effort than reading logs. Everything it does shows under its name in **Activity**.

**You stay in charge:**

- **✋ Take control** on a project's page stops agents from changing anything there until you click **Release control**.
- Agents can't upload or delete builds on their own. They ask, and their request waits in **Approvals** until you click **Approve** or **Reject**.

Agents that only have a command line can use the same features without a key, for example `blondiebuilder build "My Game" --wait`. Details for agents are in [docs/agents.md](docs/agents.md).

---

## 11. Stop, restart, start with Windows, update

- **Stop / Restart:** use the **Stop** and **Restart** buttons in the **Server** box at the bottom of the left menu. (Or close the PowerShell window it runs in.) Stopping cancels builds that are running. After **Stop**, double-click the desktop icon to start it again.
- **Open the dashboard later:** double-click the **BlondieBuilder** icon on your desktop, or go to <http://127.0.0.1:7420> in your browser.
- **Lost the desktop icon, or moved the program folder?** Run `install` again (section 3). It puts the icon back and points everything at the new place.
- **Stop it starting with Windows, and remove the desktop icon:**

  ```powershell
  & "$HOME\Documents\BlondieBuilder\bin\blondiebuilder.exe" uninstall
  ```

  Your games, history and credentials are kept.
- **Update to the newest version:** click **Stop** in the dashboard, then:

  ```powershell
  cd $HOME\Documents\BlondieBuilder; git pull; go build -o bin\blondiebuilder.exe .\cmd\blondiebuilder
  ```

  and double-click the desktop icon to start it again. Your games, history and credentials are kept: they live in `%USERPROFILE%\.blondiebuilder` (for example `C:\Users\you\.blondiebuilder`), not in the program folder.

---

## 12. Something went wrong?

| What you see | What to do |
|---|---|
| `winget` is not recognized | Install **App Installer** from the Microsoft Store, then try again. |
| `git` or `go` is not recognized | Close PowerShell and open it again (step 2.2). |
| "Unity 6000.x is not installed" | Open Unity Hub → **Installs → Install Editor** and install exactly that version. |
| "this Editor has no webgl build support" | Unity Hub → **Installs** → the ⚙ next to your version → **Add modules** → tick **WebGL Build Support**. |
| "The com.blondiebuilder package is not installed" | Do [section 5](#5-get-your-game-ready-for-builds), and remember to push the change. |
| "Could not look inside the repository" | Check the **Repository** address. For a private repository, sign in to GitHub on this PC, or create a GitHub token, save it in **Credentials** as **GitHub token**, and pick it under **Configure → GitHub token**. |
| Tests about graphics or text fail with "RenderTexture.Create failed" | Open **Configure**, untick **Run without a GPU (-nographics)**, click **Save**, then press **Rerun failed tests**. |
| "Another Unity instance has this project open" | Rare: something else is using BlondieBuilder's copy. Click **Restart** in the dashboard and build again. |
| "error CS2011: Error opening response file" | Unity's shared C# compiler was started by another Unity run that couldn't read BlondieBuilder's copy (an AI agent's sandbox, for example). BlondieBuilder stops such leftovers before each run, so run again. If it keeps happening, open Task Manager → **Details**, end the `dotnet.exe` whose command line mentions `VBCSCompiler.dll`, and run again. |
| "No valid Unity Editor license" | Open Unity Hub once and sign in, then build again. |
| The browser says the page can't be reached | BlondieBuilder isn't running. Double-click the desktop icon, or start it as in section 3. |
| Double-clicking the icon does nothing | Look in `%USERPROFILE%\.blondiebuilder\blondiebuilder.log` for the reason. If you moved the program folder, run `install` again. |
| A build is stuck | Open it and click **Cancel**. BlondieBuilder also stops any build after 90 minutes (change it in **Configure → Timeout**). |
| "under human control" (agents) | Someone clicked **Take control** on that project. Click **Release control** on the project's page. |

Still stuck? The **Console** of the job (tick **Errors only**) usually names the problem.

---

## Little dictionary

- **Repository (repo):** the place where your game's code and its history are stored, usually on GitHub.
- **Branch:** a line of work in a repository. `main` is the usual one.
- **Commit / push:** saving a set of changes (commit) and uploading them to GitHub (push).
- **Build:** turning your Unity project into a game people can run (an `.exe`, a WebGL page, …).
- **Target:** what you build for: Windows, WebGL (browser), Linux, macOS, Android, iOS.
- **Test:** a small piece of code that checks your game still works. Unity has two kinds: **EditMode** (runs in the editor) and **PlayMode** (runs the game).
- **Credential:** a password, key or token BlondieBuilder uses for you, stored encrypted.
- **Job:** one run of BlondieBuilder: a build, a test run, an upload, or a task. Jobs are numbered #1, #2, …
- **Agent:** an AI assistant that can use BlondieBuilder for you.

---

## For developers

BlondieBuilder is one Go program (`cmd/blondiebuilder`) with an engine-neutral core; Unity and Entro are its engine adapters, and nothing in the core depends on either. It stores its data in one SQLite file plus build folders and logs under `%USERPROFILE%\.blondiebuilder` (change with `-data`), and listens on `127.0.0.1:7420` (change with `-addr`).

```
cmd/blondiebuilder/       entry point, command line, install (sign-in start, desktop shortcut), exe icon (.syso)
internal/engine/          engine interface, build kinds and targets
internal/engine/unity/    Unity adapter: editor lookup, test discovery, -runTests, BuildCli, inspection
internal/engine/entro/    Entro adapter: SDK lookup, Entro checkout, entro test (TRX), entro build --result
internal/pipeline/        jobs: checkout, steps, tests, builds, publishing, tasks, retention
internal/queue/           lanes: engine jobs one at a time, uploads, script tasks
internal/automation/      schedules, intervals, new-commit triggers
internal/agent/           agent service, MCP server, keys, takeover and approvals
internal/digest/          log and test digests (errors with file:line)
internal/inspect/         looks inside a repository before cloning
internal/proc/            process runner: kills whole process trees, below-normal priority, log tailing, mutes job audio
internal/secrets/         DPAPI-encrypted credential vault
internal/publish/         itch.io and script publishers
internal/store/           SQLite
internal/web/             dashboard (server-rendered, English and 繁體中文)
unity/com.blondiebuilder/ Unity package (BuildCli)
assets/                   logo, exe icon and version details (blondiebuilder.rc), make-resources.ps1
tools/stats/              read-only numbers from the job history: digest vs log size, who started jobs, approvals
tools/res2syso/           turns rc.exe output into the .syso the Go linker embeds
testdata/unity-sample/    minimal Unity project for end-to-end runs
docs/agents.md            MCP tools, command line, takeover, automations
docs/engine-contract.md   how the core talks to engines; adding an engine
```

```powershell
go test ./...
go vet ./...
```

**Exe icon and version.** `cmd/blondiebuilder/rsrc_windows_amd64.syso` holds the icon and the version details shown in the exe's Properties. It is committed, so a normal `go build` needs nothing extra. After changing `assets/blondiebuilder.ico` or the version in `assets/blondiebuilder.rc`, run `assets\make-resources.ps1`; it needs the Windows SDK's `rc.exe`, which comes with the Visual Studio installer.

**Commands.** With no command it runs the server in this window. `install` adds the sign-in start (the per-user Run key) and the desktop shortcut, then starts the server in the background. `uninstall` removes both. `open` starts the server in the background if it isn't running and opens the dashboard; the shortcut runs this. Every other command (`build`, `job`, `log`, …) is the agent command line in [docs/agents.md](docs/agents.md).

**Why not AppData.** Packaged Windows apps, the Claude desktop app among them, redirect AppData for every program they start into a private folder of their own. A copy started by an agent and a copy started from the desktop icon would then see different data. Nothing redirects the profile folder itself. Older versions kept their data in `%LOCALAPPDATA%\BlondieBuilder`; it is moved over the first time the server starts.

**Security notes.** It answers only on `127.0.0.1`; a request from this PC with a foreign `Host` header is refused (DNS rebinding), and cross-site form posts are refused. Other devices (for example a phone over Tailscale, via **Settings → Extra listen address**) must sign in with the dashboard password. WebGL builds play from the port after each listen address (7421 next to 7420): a build is game code, and from another port its requests to the dashboard are same-site rather than same-origin, so they are refused. A Git token is sent only to the repository's own host, never to submodule or LFS servers elsewhere. Credential values are encrypted with DPAPI under your Windows account plus a per-install salt, handed to builds only as environment variables, and masked in every log and message. Agent keys are stored hashed. Takeover and approvals stop agents that use their tools from acting as you; they are not a security boundary against code that runs as you on this PC.
