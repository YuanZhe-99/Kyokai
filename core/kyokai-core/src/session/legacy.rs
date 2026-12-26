use serde::Deserialize;

/// 0.4.0's permissions.
#[derive(Deserialize, Debug, PartialEq)]
#[serde(rename_all = "kebab-case")]
pub enum Permission {
    ViewScreen,
    ControlInput,
    RunAiTask,
    ApproveAiAction,
    Clipboard,
    Files,
    HearSound,
}

/// 0.4.0's host_hello.
#[derive(Deserialize)]
#[allow(dead_code)]
pub struct HostHello {
    pub protocol: u32,
    pub version: String,
    pub source: String,
    pub device_key: String,
    pub signature: String,
}

/// 0.4.0's client_hello.
#[derive(Deserialize)]
#[allow(dead_code)]
pub struct ClientHello {
    pub protocol: u32,
    pub version: String,
    pub device_key: String,
    pub signature: String,
    pub want: Vec<Permission>,
    pub requests: Option<[String; 2]>,
    #[serde(default)]
    pub resume: Option<String>,
}

/// 0.4.0's verdict.
#[derive(Deserialize)]
#[allow(dead_code)]
pub struct Verdict {
    pub accepted: bool,
    #[serde(default)]
    pub granted: Vec<Permission>,
}
