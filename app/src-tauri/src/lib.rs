use serde::Serialize;
use std::process::Command;
use std::sync::Mutex;
use tauri::{
    menu::{Menu, MenuItem},
    tray::{MouseButton, MouseButtonState, TrayIconBuilder, TrayIconEvent},
    AppHandle, Emitter, Manager, RunEvent, WindowEvent,
};
use tauri_plugin_global_shortcut::{Code, GlobalShortcutExt, Modifiers, Shortcut, ShortcutState};
use tauri_plugin_shell::{
    process::{CommandChild, CommandEvent},
    ShellExt,
};

#[derive(Clone, Serialize)]
pub struct DaemonConfig {
    pub addr: String,
    pub token: String,
}

pub struct DaemonState {
    pub config: Mutex<Option<DaemonConfig>>,
    pub child: Mutex<Option<CommandChild>>,
}

impl DaemonState {
    pub fn kill_sidecar(&self) {
        if let Ok(mut guard) = self.child.lock() {
            if let Some(child) = guard.take() {
                let _ = child.kill();
            }
        }
    }
}

#[tauri::command]
fn get_daemon_config(state: tauri::State<'_, DaemonState>) -> Option<DaemonConfig> {
    state.config.lock().ok().and_then(|g| g.clone())
}

#[tauri::command]
fn open_file(path: String) -> Result<(), String> {
    #[cfg(target_os = "windows")]
    {
        Command::new("cmd")
            .args(["/C", "start", "", &path])
            .spawn()
            .map_err(|e| e.to_string())?;
    }
    #[cfg(target_os = "macos")]
    {
        Command::new("open").arg(&path).spawn().map_err(|e| e.to_string())?;
    }
    #[cfg(target_os = "linux")]
    {
        Command::new("xdg-open").arg(&path).spawn().map_err(|e| e.to_string())?;
    }
    Ok(())
}

#[tauri::command]
fn reveal_in_folder(path: String) -> Result<(), String> {
    #[cfg(target_os = "windows")]
    {
        Command::new("explorer")
            .args(["/select,", &path])
            .spawn()
            .map_err(|e| e.to_string())?;
    }
    #[cfg(target_os = "macos")]
    {
        Command::new("open")
            .args(["-R", &path])
            .spawn()
            .map_err(|e| e.to_string())?;
    }
    #[cfg(target_os = "linux")]
    {
        if let Some(parent) = std::path::Path::new(&path).parent() {
            Command::new("xdg-open")
                .arg(parent)
                .spawn()
                .map_err(|e| e.to_string())?;
        }
    }
    Ok(())
}

#[tauri::command]
fn hide_window(window: tauri::WebviewWindow) {
    let _ = window.hide();
}

fn show_and_focus_main(app: &AppHandle) {
    if let Some(win) = app.get_webview_window("main") {
        let _ = win.unminimize();
        let _ = win.show();
        let _ = win.set_focus();
        let _ = win.emit("sfos://focus-search", ());
    }
}

fn parse_sfos_ready(line: &str) -> Option<DaemonConfig> {
    let trimmed = line.trim();
    if !trimmed.starts_with("SFOS_READY ") {
        return None;
    }
    let mut addr = String::new();
    let mut token = String::new();
    for part in trimmed.split_whitespace().skip(1) {
        if let Some(v) = part.strip_prefix("addr=") {
            addr = v.to_string();
        } else if let Some(v) = part.strip_prefix("token=") {
            token = v.to_string();
        }
    }
    if !addr.is_empty() && !token.is_empty() {
        Some(DaemonConfig { addr, token })
    } else {
        None
    }
}

fn spawn_daemon_sidecar(app: &AppHandle) {
    let sidecar_cmd = match app.shell().sidecar("sfos-daemon") {
        Ok(c) => c.args(["-addr", "127.0.0.1:0"]),
        Err(e) => {
            eprintln!("[SFOS] Failed to prepare sidecar: {e}");
            return;
        }
    };

    match sidecar_cmd.spawn() {
        Ok((mut rx, child)) => {
            let state = app.state::<DaemonState>();
            if let Ok(mut guard) = state.child.lock() {
                *guard = Some(child);
            }

            let app_handle = app.clone();
            tauri::async_runtime::spawn(async move {
                while let Some(event) = rx.recv().await {
                    match event {
                        CommandEvent::Stdout(bytes) => {
                            let text = String::from_utf8_lossy(&bytes);
                            for line in text.lines() {
                                if let Some(cfg) = parse_sfos_ready(line) {
                                    let st = app_handle.state::<DaemonState>();
                                    if let Ok(mut g) = st.config.lock() {
                                        *g = Some(cfg.clone());
                                    }
                                    let _ = app_handle.emit("sfos://daemon-ready", cfg);
                                }
                            }
                        }
                        CommandEvent::Stderr(bytes) => {
                            let text = String::from_utf8_lossy(&bytes);
                            eprintln!("[sfos-daemon] {}", text.trim_end());
                        }
                        CommandEvent::Terminated(payload) => {
                            eprintln!("[sfos-daemon] exited with code {:?}", payload.code);
                            break;
                        }
                        _ => {}
                    }
                }
            });
        }
        Err(e) => {
            eprintln!("[SFOS] Failed to spawn sfos-daemon sidecar: {e}");
        }
    }
}

#[cfg_attr(mobile, tauri::mobile_entry_point)]
pub fn run() {
    let app = tauri::Builder::default()
        .plugin(tauri_plugin_shell::init())
        .plugin(tauri_plugin_dialog::init())
        .plugin(
            tauri_plugin_global_shortcut::Builder::new()
                .with_handler(|app, shortcut, event| {
                    if event.state() == ShortcutState::Pressed {
                        let alt_space = Shortcut::new(Some(Modifiers::ALT), Code::Space);
                        if shortcut == &alt_space {
                            show_and_focus_main(app);
                        }
                    }
                })
                .build(),
        )
        .manage(DaemonState {
            config: Mutex::new(None),
            child: Mutex::new(None),
        })
        .setup(|app| {
            // 1. Spawn Go sfos-daemon sidecar & handshake SFOS_READY
            spawn_daemon_sidecar(app.handle());

            // 2. Register System Tray ("Aç" & "Tamamen Çık")
            let open_item = MenuItem::with_id(app, "open", "Aç (Alt+Space)", true, None::<&str>)?;
            let quit_item = MenuItem::with_id(app, "quit", "Tamamen Çık", true, None::<&str>)?;
            let menu = Menu::with_items(app, &[&open_item, &quit_item])?;

            let mut tray_builder = TrayIconBuilder::new()
                .menu(&menu)
                .tooltip("Semantic File OS")
                .on_menu_event(|app, event| match event.id.as_ref() {
                    "open" => show_and_focus_main(app),
                    "quit" => {
                        app.state::<DaemonState>().kill_sidecar();
                        app.exit(0);
                    }
                    _ => {}
                })
                .on_tray_icon_event(|tray, event| {
                    if let TrayIconEvent::Click {
                        button: MouseButton::Left,
                        button_state: MouseButtonState::Up,
                        ..
                    } = event
                    {
                        show_and_focus_main(tray.app_handle());
                    }
                });

            if let Some(icon) = app.default_window_icon() {
                tray_builder = tray_builder.icon(icon.clone());
            }
            tray_builder.build(app)?;

            // 3. Register global Alt+Space shortcut
            let alt_space = Shortcut::new(Some(Modifiers::ALT), Code::Space);
            if let Err(e) = app.global_shortcut().register(alt_space) {
                eprintln!("[SFOS] Alt+Space shortcut registration warning: {e}");
            }

            Ok(())
        })
        .on_window_event(|window, event| {
            // Minimize to System Tray when user clicks X
            if let WindowEvent::CloseRequested { api, .. } = event {
                api.prevent_close();
                let _ = window.hide();
            }
        })
        .invoke_handler(tauri::generate_handler![
            get_daemon_config,
            open_file,
            reveal_in_folder,
            hide_window
        ])
        .build(tauri::generate_context!())
        .expect("error while building Semantic File OS");

    app.run(|app_handle, event| {
        if let RunEvent::Exit = event {
            app_handle.state::<DaemonState>().kill_sidecar();
        }
    });
}
