package runner

import (
	"context"
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
	"golang.org/x/sys/windows"
)

func desktopScriptFixture(t *testing.T) domain.RunnerTask {
	return domain.RunnerTask{Provider: desktopScriptProvider, ID: "desk", Attempt: 1, RunnerID: "win", RunID: "r", NodeID: "n",
		Workspace: filepath.Join(t.TempDir(), "窗口 测试", "runs", "r", "workspace"), Command: "exit 23",
		Sandbox:    &domain.RunnerSandboxSpec{Profile: domain.SandboxProfile{Driver: domain.SandboxDriverWindowsDirect, ProjectID: "p", ID: "windows-direct-p-win", DirectRunnerID: "win"}},
		Invocation: &domain.RunnerInvocation{RunID: "r", NodeID: "n", DirectScriptLanguage: "powershell", OutputFiles: []string{"window.png"}}}
}

func TestDesktopScriptProjection(t *testing.T) {
	task := desktopScriptFixture(t)
	task.Invocation.CodexAPIKey = "unused"
	task.Args = []string{"a"}
	wire, err := ProjectDesktopTask(task)
	if err != nil {
		t.Fatal(err)
	}
	again, err := ProjectDesktopTask(wire)
	if err != nil || !reflect.DeepEqual(wire, again) || wire.Provider != "windows-desktop" || wire.Invocation.CodexAPIKey != "" || len(wire.Invocation.OutputFiles) != 0 || len(task.Invocation.OutputFiles) != 1 {
		t.Fatal("unexpected desktop projection", err)
	}
	wire.Args[0] = "changed"
	if task.Args[0] != "a" {
		t.Fatal("mutated claim")
	}
	if _, err := ProjectBackgroundTask(wire); err == nil {
		t.Fatal("worker accepted desktop")
	}
	for name, change := range map[string]func(*domain.RunnerTask){
		"worker":     func(v *domain.RunnerTask) { v.Provider = "terminal" },
		"AI":         func(v *domain.RunnerTask) { v.Provider = "codex" },
		"empty":      func(v *domain.RunnerTask) { v.Provider = "" },
		"system":     func(v *domain.RunnerTask) { v.Action = "windows_system_script" },
		"binding":    func(v *domain.RunnerTask) { v.RunnerID = "other" },
		"prompt":     func(v *domain.RunnerTask) { v.Prompt = "not a script" },
		"credential": func(v *domain.RunnerTask) { v.ProjectCredentialIDs = []string{"test"} },
		"workspace":  func(v *domain.RunnerTask) { v.Workspace = "relative" },
		"untyped":    func(v *domain.RunnerTask) { v.Invocation = nil },
	} {
		bad := task
		change(&bad)
		if _, err := ProjectDesktopTask(bad); err == nil {
			t.Fatal(name)
		}
		got, err := RunDesktopTask(t.Context(), bad, nil)
		if err != nil || got.Status != domain.RunnerTaskFailed || got.ExitCode != nil {
			t.Fatal(name, err)
		}
	}
}

func TestDesktopScriptExit(t *testing.T) {
	systemToolsOnly(t)
	task := desktopScriptFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	got, err := RunDesktopTask(ctx, task, nil)
	if err != nil || got.Status != domain.RunnerTaskFailed || got.ExitCode == nil || *got.ExitCode != 23 {
		t.Fatal(got, err)
	}
	cancel()
	got, err = RunDesktopTask(ctx, task, nil)
	if err != nil || got.Status != domain.RunnerTaskCanceled || got.ExitCode != nil {
		t.Fatal(got, err)
	}
}

// Only render this script's own off-screen client area. No screen DC, enumeration,
// foreground selection or fallback capture. No other windows are queried.
const desktopWindowScript = `
Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing
Add-Type -ReferencedAssemblies System.Windows.Forms,System.Drawing -TypeDefinition @'
using System;
using System.Windows.Forms;
using System.Drawing;
using System.Runtime.InteropServices;
public sealed class Fixture : Form {
  protected override bool ShowWithoutActivation { get { return true; } }
  [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr window, out uint owner);
  [DllImport("user32.dll")] public static extern bool PrintWindow(IntPtr window, IntPtr dc, uint flags);
  void PaintTarget(Graphics g) {
    g.Clear(Color.FromArgb(12,73,141));
    using (var brush = new SolidBrush(Color.FromArgb(246,164,38)))
      g.FillRectangle(brush,48,0,48,48);
  }
  protected override void OnPaint(PaintEventArgs e) { PaintTarget(e.Graphics); }
  protected override void WndProc(ref Message m) {
    if ((m.Msg == 0x317 || m.Msg == 0x318) && m.WParam != IntPtr.Zero) {
      using (var g = Graphics.FromHdc(m.WParam)) PaintTarget(g);
      return;
    }
    base.WndProc(ref m);
  }
}
'@
$form = New-Object Fixture
try {
 $form.Text=$args[0]
 $form.AutoScaleMode='None'
 $form.ClientSize=[Drawing.Size]::new(96,48)
 $form.ShowInTaskbar=$false
 $form.StartPosition='Manual'
 $form.Location=[Drawing.Point]::new(-32000,-32000)
 $form.Show()
 $form.Update()
 $hwnd=$form.Handle
 [uint32]$owner=0
 if (![Fixture]::GetWindowThreadProcessId($hwnd,[ref]$owner) -or $owner -ne $PID) {throw 'wrong owner'}
 $session=[Diagnostics.Process]::GetCurrentProcess().SessionId
 if ($session -ne [int]$args[1] -or $session -eq 0) {throw 'wrong session'}
 $bmp=[Drawing.Bitmap]::new(96,48,[Drawing.Imaging.PixelFormat]::Format24bppRgb)
 try {
  $g=[Drawing.Graphics]::FromImage($bmp)
  try {
   $dc=$g.GetHdc()
   try { if (![Fixture]::PrintWindow($hwnd,$dc,1)) {throw 'client capture failed'} }
   finally { $g.ReleaseHdc($dc) }
  } finally { $g.Dispose() }
  if ($form.Handle -ne $hwnd -or $form.Text -ne $args[0]) {throw 'window changed'}
  $bmp.Save([IO.Path]::Combine($env:AGENTFLOW_WORKSPACE,'window.png'),[Drawing.Imaging.ImageFormat]::Png)
  Write-Output "$($form.Text) session=$session pid=$owner hwnd=$hwnd"
 } finally { $bmp.Dispose() }
} finally { $form.Dispose() }
`

func TestDesktopScriptWindow(t *testing.T) {
	systemToolsOnly(t)
	if windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("requires a non-elevated desktop test process")
	}
	var session uint32
	if err := windows.ProcessIdToSessionId(uint32(os.Getpid()), &session); err != nil {
		t.Fatal(err)
	}
	if session == 0 {
		t.Skip("requires interactive Windows session")
	}
	task := desktopScriptFixture(t)
	marker := fmt.Sprintf("window-%d", time.Now().UnixNano())
	task.Command = desktopWindowScript
	task.Args = []string{marker, fmt.Sprint(session)}
	wire, err := ProjectDesktopTask(task)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var output strings.Builder
	got, err := RunDesktopTask(ctx, wire, func(ev domain.RunnerTaskEvent) error { output.WriteString(ev.Data); return nil })
	if err != nil || got.Status != domain.RunnerTaskSuccess || got.ExitCode == nil || *got.ExitCode != 0 || !strings.Contains(output.String(), marker) || !strings.Contains(got.Result, marker) {
		t.Fatal(got, err, output.String())
	}
	f, err := os.Open(filepath.Join(task.Workspace, task.Invocation.OutputFiles[0]))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != 96 || img.Bounds().Dy() != 48 {
		t.Fatal(img.Bounds())
	}
	for x, want := range map[int][3]uint32{24: {12, 73, 141}, 72: {246, 164, 38}} {
		r, g, b, _ := img.At(x, 24).RGBA()
		if actual := [3]uint32{r >> 8, g >> 8, b >> 8}; actual != want {
			t.Fatalf("client x=%d got %v want %v", x, actual, want)
		}
	}
	t.Logf("%s client=96x48 both color samples matched", strings.TrimSpace(got.Result))
}
