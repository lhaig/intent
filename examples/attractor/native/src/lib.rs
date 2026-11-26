use serde_json::Value;
use std::collections::BTreeMap;
use std::fs::{self, File, OpenOptions};
use std::io::{Read, Write};
use std::path::Path;
use std::sync::OnceLock;

static RUN_LOCK: OnceLock<File> = OnceLock::new();

pub fn lock_run(directory: String, create: bool) -> Result<(), String> {
    let directory = Path::new(&directory);
    if create {
        fs::create_dir_all(directory).map_err(|error| error.to_string())?;
    }

    let file = OpenOptions::new()
        .create(true)
        .truncate(false)
        .read(true)
        .write(true)
        .open(directory.join("run.lock"))
        .map_err(|error| error.to_string())?;
    file.try_lock()
        .map_err(|error| format!("cannot lock {}: {error}", directory.display()))?;
    RUN_LOCK
        .set(file)
        .map_err(|_| "this process already holds a run lock".to_string())
}

pub fn replace_file(path: String, content: String) -> Result<(), String> {
    let path = Path::new(&path);
    let parent = path
        .parent()
        .ok_or_else(|| "checkpoint requires a parent directory".to_string())?;
    let mut options = OpenOptions::new();
    options.write(true).create_new(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        options.mode(0o600);
    }

    let (temporary, mut file) = (0..u64::MAX)
        .find_map(|sequence| {
            let candidate = path.with_extension(format!("{}.{}.tmp", std::process::id(), sequence));
            match options.open(&candidate) {
                Ok(file) => Some(Ok((candidate, file))),
                Err(error) if error.kind() == std::io::ErrorKind::AlreadyExists => None,
                Err(error) => Some(Err(error.to_string())),
            }
        })
        .ok_or_else(|| "could not allocate a checkpoint temporary file".to_string())??;

    let saved = file
        .write_all(content.as_bytes())
        .and_then(|()| file.sync_all());
    drop(file);
    if let Err(error) = saved.and_then(|()| fs::rename(&temporary, path)) {
        let _ = fs::remove_file(&temporary);
        return Err(error.to_string());
    }
    #[cfg(unix)]
    File::open(parent)
        .and_then(|directory| directory.sync_all())
        .map_err(|error| error.to_string())?;
    Ok(())
}

pub fn quote(value: String) -> String {
    Value::String(value).to_string()
}

pub fn decode_list(value: String) -> Result<Vec<String>, String> {
    serde_json::from_str(&value).map_err(|error| error.to_string())
}

pub fn decode_string_map(value: String) -> Result<Vec<String>, String> {
    let fields: BTreeMap<String, String> =
        serde_json::from_str(&value).map_err(|error| error.to_string())?;
    Ok(fields
        .into_iter()
        .flat_map(|(key, value)| [key, value])
        .collect())
}

pub fn decode_count_map(value: String) -> Result<Vec<String>, String> {
    let fields: BTreeMap<String, u64> =
        serde_json::from_str(&value).map_err(|error| error.to_string())?;
    Ok(fields
        .into_iter()
        .flat_map(|(key, value)| [key, value.to_string()])
        .collect())
}

fn now_ms() -> i64 {
    use std::time::{SystemTime, UNIX_EPOCH};

    let elapsed = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default();
    i64::try_from(elapsed.as_millis()).unwrap_or(i64::MAX)
}

fn stage_component(node: &str) -> Result<String, String> {
    use std::fmt::Write;

    let mut component = String::with_capacity(node.len());
    for byte in node.bytes() {
        if byte.is_ascii_alphanumeric() || byte == b'_' || byte == b'-' {
            component.push(char::from(byte));
        } else {
            write!(component, "%{byte:02X}").map_err(|error| error.to_string())?;
        }
    }
    Ok(component)
}

fn require_stage_directory(path: &Path) -> Result<(), String> {
    let metadata = path.symlink_metadata().map_err(|error| error.to_string())?;
    if !metadata.is_dir() {
        return Err(format!("stage path {} must be a directory", path.display()));
    }
    Ok(())
}

pub fn stage_directory(root: String, node: String) -> Result<String, String> {
    let stage = Path::new(&root).join(stage_component(&node)?);
    match fs::create_dir(&stage) {
        Ok(()) => {}
        Err(error) if error.kind() == std::io::ErrorKind::AlreadyExists => {
            require_stage_directory(&stage)?;
        }
        Err(error) => return Err(error.to_string()),
    }
    Ok(stage.to_string_lossy().into_owned())
}

pub fn read_stage_artifact(root: String, stage: String, name: String) -> Result<String, String> {
    const LIMIT: u64 = 64 * 1024;
    if name.is_empty()
        || name.starts_with('.')
        || !name
            .bytes()
            .all(|byte| byte.is_ascii_alphanumeric() || b"._-".contains(&byte))
    {
        return Err(format!("invalid artifact file name {name:?}"));
    }
    let root = Path::new(&root)
        .canonicalize()
        .map_err(|error| error.to_string())?;
    let stage_path = root.join(stage_component(&stage)?);
    require_stage_directory(&stage_path)?;
    let path = stage_path.join(name);
    let metadata = path.symlink_metadata().map_err(|error| error.to_string())?;
    if !metadata.is_file() {
        return Err("artifact must be a regular file".to_string());
    }
    let file = File::open(path).map_err(|error| error.to_string())?;
    let mut bytes = Vec::new();
    file.take(LIMIT + 1)
        .read_to_end(&mut bytes)
        .map_err(|error| error.to_string())?;
    if bytes.len() as u64 > LIMIT {
        return Err("artifact exceeds the 64 KiB limit".to_string());
    }
    String::from_utf8(bytes).map_err(|_| "artifact is not valid UTF-8".to_string())
}

pub fn retry_deadline(delay_ms: i64, jitter: bool) -> i64 {
    use std::hash::{BuildHasher, RandomState};

    let delay_ms = if jitter {
        let sample = (RandomState::new().hash_one(now_ms()) % 1001) as i64;
        delay_ms * (500 + sample) / 1000
    } else {
        delay_ms
    };
    now_ms().saturating_add(delay_ms)
}

pub fn wait_until(deadline: i64) {
    if let Ok(delay_ms) = u64::try_from(deadline - now_ms()) {
        std::thread::sleep(std::time::Duration::from_millis(delay_ms));
    }
}

pub fn post_completion(
    url: String,
    headers: String,
    body: String,
    timeout_ms: i64,
) -> Result<String, String> {
    let headers: BTreeMap<String, String> =
        serde_json::from_str(&headers).map_err(|error| error.to_string())?;
    let mut client = reqwest::blocking::Client::builder();
    if timeout_ms > 0 {
        client = client.timeout(std::time::Duration::from_millis(timeout_ms as u64));
    }
    let client = client.build().map_err(|error| error.to_string())?;
    let mut request = client.post(url);
    for (key, value) in headers {
        request = request.header(key, value);
    }
    let response = request.body(body).send().map_err(completion_error)?;
    let status = response.status();
    if status.as_u16() == 429 || status.is_server_error() {
        return Err(format!("provider transient error: HTTP {status}"));
    }
    if !status.is_success() {
        return Err(format!("provider returned HTTP {status}"));
    }
    response.text().map_err(completion_error)
}

fn completion_error(error: reqwest::Error) -> String {
    if error.is_timeout() || error.is_connect() || error.is_body() {
        format!("provider transient error: {}", error.without_url())
    } else {
        format!("provider request error: {}", error.without_url())
    }
}

pub fn read_answer(question: String, timeout_ms: i64) -> Result<Option<String>, String> {
    use std::sync::mpsc::{sync_channel, Receiver, RecvTimeoutError};
    use std::sync::Mutex;
    use std::time::Duration;

    type Answer = Result<String, String>;
    static ANSWERS: OnceLock<Mutex<Receiver<Answer>>> = OnceLock::new();

    eprintln!("{question}");
    let answers = ANSWERS.get_or_init(|| {
        let (send, receive) = sync_channel(1);
        std::thread::spawn(move || loop {
            let mut line = String::new();
            let answer = match std::io::stdin().read_line(&mut line) {
                Ok(0) => break,
                Ok(_) => Ok(line.trim().to_string()),
                Err(error) => {
                    let _ = send.send(Err(error.to_string()));
                    break;
                }
            };
            if send.send(answer).is_err() {
                break;
            }
        });
        Mutex::new(receive)
    });
    let answers = answers.lock().map_err(|error| error.to_string())?;
    let received = if timeout_ms > 0 {
        answers.recv_timeout(Duration::from_millis(timeout_ms as u64))
    } else {
        answers.recv().map_err(|_| RecvTimeoutError::Disconnected)
    };
    match received {
        Ok(answer) => answer.map(Some),
        Err(RecvTimeoutError::Timeout) => Ok(None),
        Err(RecvTimeoutError::Disconnected) => Err("human skipped interaction".to_string()),
    }
}

pub fn run_tool(command: String, timeout_ms: i64, stage_dir: String) -> Result<String, String> {
    use std::process::{Command, Stdio};
    use std::time::Duration;

    let timeout = Duration::from_millis(
        u64::try_from(timeout_ms).map_err(|_| "tool timeout must be non-negative".to_string())?,
    );
    let output_dir = tempfile::tempdir().map_err(|error| error.to_string())?;
    let stdout_path = output_dir.path().join("stdout");
    let stderr_path = output_dir.path().join("stderr");
    let stdout = File::create(&stdout_path).map_err(|error| error.to_string())?;
    let stderr = File::create(&stderr_path).map_err(|error| error.to_string())?;

    #[cfg(unix)]
    let mut process = {
        use std::os::unix::process::CommandExt;
        let mut shell = Command::new("sh");
        shell.args(["-c", &command]).process_group(0);
        shell
    };
    #[cfg(windows)]
    let mut process = {
        let mut shell = Command::new("cmd");
        shell.args(["/C", &command]);
        shell
    };

    if stage_dir.is_empty() {
        process.env_remove("ATTRACTOR_STAGE_DIR");
    } else {
        let stage_dir = fs::canonicalize(stage_dir).map_err(|error| error.to_string())?;
        match fs::remove_file(stage_dir.join("status.json")) {
            Ok(()) => {}
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => {}
            Err(error) => return Err(error.to_string()),
        }
        process.env("ATTRACTOR_STAGE_DIR", stage_dir);
    }

    let mut child = process
        .stdin(Stdio::null())
        .stdout(stdout)
        .stderr(stderr)
        .spawn()
        .map_err(|error| error.to_string())?;
    let status = wait_for_tool(&mut child, timeout)?;
    if !status.success() {
        let bytes = fs::read(&stderr_path).map_err(|error| error.to_string())?;
        let message = String::from_utf8_lossy(&bytes);
        if message.trim().is_empty() {
            return Err(format!("tool exited with {status}"));
        }
        return Err(format!("tool exited with {status}: {}", message.trim()));
    }

    let bytes = fs::read(stdout_path).map_err(|error| error.to_string())?;
    Ok(String::from_utf8_lossy(&bytes).into_owned())
}

fn wait_for_tool(
    child: &mut std::process::Child,
    timeout: std::time::Duration,
) -> Result<std::process::ExitStatus, String> {
    use std::time::{Duration, Instant};

    if timeout.is_zero() {
        return child.wait().map_err(|error| error.to_string());
    }

    let start = Instant::now();
    loop {
        if let Some(status) = child.try_wait().map_err(|error| error.to_string())? {
            return Ok(status);
        }
        let remaining = timeout.saturating_sub(start.elapsed());
        if remaining.is_zero() {
            #[cfg(unix)]
            if let Ok(pid) = libc::pid_t::try_from(child.id()) {
                // The child created its own group so the timeout also stops
                // the shell's command pipeline.
                unsafe { libc::kill(-pid, libc::SIGKILL) };
            }
            let _ = child.kill();
            let _ = child.wait();
            return Err(format!("tool timed out after {} ms", timeout.as_millis()));
        }
        std::thread::sleep(remaining.min(Duration::from_millis(10)));
    }
}
