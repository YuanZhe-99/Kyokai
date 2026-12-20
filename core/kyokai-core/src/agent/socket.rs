//! Filesystem boundary of the native session agent on Unix.
use std::io;
use std::os::unix::fs::{FileTypeExt, MetadataExt, PermissionsExt};
use std::os::unix::net::{UnixListener, UnixStream};
use std::path::Path;

/// The helper's writer closes both halves on replacement so the cloned reader also exits.
pub(super) struct Writer(pub(super) UnixStream);

impl io::Write for Writer {
    /// Sends bytes to the active agent.
    fn write(&mut self, bytes: &[u8]) -> io::Result<usize> {
        self.0.write(bytes)
    }

    /// Flushes the socket after each complete message.
    fn flush(&mut self) -> io::Result<()> {
        self.0.flush()
    }
}

impl Drop for Writer {
    /// Interrupts pending reads even when another handle still refers to the connection.
    fn drop(&mut self) {
        let _ = self.0.shutdown(std::net::Shutdown::Both);
    }
}

/// Opens the agent listener in the helper's protected runtime directory.
pub fn listen(socket: &Path) -> io::Result<UnixListener> {
    match std::fs::symlink_metadata(socket) {
        Ok(before) => {
            if !before.file_type().is_socket()
                || !matches!(UnixStream::connect(socket), Err(e) if e.kind()==io::ErrorKind::ConnectionRefused)
            {
                return Err(io::ErrorKind::AddrInUse.into());
            }
            let after = std::fs::symlink_metadata(socket)?;
            if !after.file_type().is_socket()
                || before.dev() != after.dev()
                || before.ino() != after.ino()
            {
                return Err(io::ErrorKind::AddrInUse.into());
            }
            std::fs::remove_file(socket)?;
        }
        Err(e) if e.kind() == io::ErrorKind::NotFound => (),
        Err(e) => return Err(e),
    }
    let listener = UnixListener::bind(socket)?;
    std::fs::set_permissions(socket, std::fs::Permissions::from_mode(0o666))?;
    Ok(listener)
}

/// Checks the agent's user against the active console session.
pub fn session_user(uid: u32, active: Option<u32>) -> bool {
    if uid == 0 {
        return cfg!(target_os = "macos") && active.is_none();
    }
    Some(uid) == active
}

/// Reads the non-root active user of the logind seat.
#[cfg(target_os = "linux")]
pub fn seat_uid(text: &str) -> Option<u32> {
    let mut ids = text.lines().filter_map(|l| l.strip_prefix("ACTIVE_UID="));
    let uid = ids.next()?.trim().parse().ok()?;
    (uid != 0 && ids.next().is_none()).then_some(uid)
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Linux starts its agent in the graphical user session and has no login-window agent.
    #[cfg(target_os = "linux")]
    #[test]
    fn only_the_graphical_user_is_an_agent() {
        assert!(session_user(1000, Some(1000)));
        assert!(!session_user(1001, Some(1000)));
        assert!(!session_user(0, None));
        assert!(!session_user(0, Some(1000)));
    }

    /// A stale socket can be replaced. A file and an active listener must survive.
    #[test]
    fn session_listener_preserves_files_and_active_sockets() {
        let dir = std::env::temp_dir().join(format!("kyokai-agent-{}", std::process::id()));
        std::fs::create_dir(&dir).unwrap();
        let path = dir.join("agent.sock");
        std::fs::write(&path, b"keep").unwrap();
        let file_ok = listen(&path).is_err() && std::fs::read(&path).unwrap() == b"keep";
        std::fs::remove_file(&path).unwrap();
        let first = listen(&path).unwrap();
        let active_ok = listen(&path).is_err();
        drop(first);
        drop(listen(&path).unwrap());
        std::fs::remove_dir_all(dir).unwrap();
        assert!(
            file_ok && active_ok,
            "preserved regular file {file_ok}, active socket {active_ok}"
        );
    }

    /// An ambiguous seat must not authorize either account.
    #[cfg(target_os = "linux")]
    #[test]
    fn the_seat_s_active_user_is_read() {
        let seat = "# This is private data. Do not parse.\nIS_SEAT0=1\nCAN_GRAPHICAL=1\nACTIVE=2\nACTIVE_UID=1000\nSESSIONS=2 c1\nUIDS=1000 120\n";
        assert_eq!(seat_uid(seat), Some(1000));
        assert_eq!(seat_uid("ACTIVE_UID=0\n"), None, "root (a greeter)");
        assert_eq!(seat_uid("IS_SEAT0=1\n"), None, "nobody signed in");
        assert_eq!(seat_uid("ACTIVE_UID=1000\nACTIVE_UID=1001\n"), None);
    }
}
