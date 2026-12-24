//! 安装代次和设备身份。平台层只负责按键访问原生存储。
use ring::rand::{SecureRandom, SystemRandom};
use serde::{Deserialize, Serialize};
use std::sync::Mutex;

static INITIALIZE: Mutex<()> = Mutex::new(());

/// 平台读写失败与键不存在必须分开处理。
pub trait Storage: Send + Sync {
    fn read(&self, key: &str) -> Result<Option<Vec<u8>>, String>;
    fn write(&self, key: &str, value: Option<&[u8]>) -> Result<(), String>;
}

#[derive(Serialize, Deserialize)]
struct Envelope {
    installation: String,
    credentials: Vec<u8>,
}

pub struct Installation {
    pub device_id: String,
    pub id: String,
    pub credentials: Option<Vec<u8>>,
}

fn uuid() -> Result<String, String> {
    let mut bytes = [0; 16];
    SystemRandom::new()
        .fill(&mut bytes)
        .map_err(|_| "无法生成设备标识")?;
    bytes[6] = (bytes[6] & 15) | 64;
    bytes[8] = (bytes[8] & 63) | 128;
    let id = u128::from_be_bytes(bytes);
    let hex = format!("{id:032x}");
    Ok(format!(
        "{}-{}-{}-{}-{}",
        &hex[..8],
        &hex[8..12],
        &hex[12..16],
        &hex[16..20],
        &hex[20..]
    ))
}

fn identifier(value: Option<Vec<u8>>) -> Option<String> {
    let s = String::from_utf8(value?).ok()?;
    (s.len() == 36
        && s.bytes().enumerate().all(|(i, b)| match i {
            8 | 13 | 18 | 23 => b == b'-',
            _ => b.is_ascii_hexdigit(),
        }))
    .then_some(s)
}

impl Installation {
    /// 所有读取完成后再决定是否重置。最后提交安装标识，中断后可重复执行。
    pub fn open(store: &dyn Storage) -> Result<Self, String> {
        let _lock = INITIALIZE.lock().map_err(|_| "安装状态不可用")?;
        let device = identifier(store.read("device")?);
        let marker = identifier(store.read("preferences")?);
        let file = identifier(store.read("marker")?);
        let secure = identifier(store.read("installation")?);
        let session = store.read("session")?;
        let valid = device.is_some() && marker.is_some() && marker == file && marker == secure;
        let id = if valid { marker.unwrap() } else { uuid()? };
        let credentials = session
            .as_deref()
            .and_then(|data| serde_json::from_slice::<Envelope>(data).ok())
            .filter(|record| valid && record.installation == id)
            .map(|record| record.credentials);
        if session.is_some() && credentials.is_none() {
            store.write("session", None)?;
        }
        let device_id = match device {
            Some(id) => id,
            None => {
                let value = uuid()?;
                store.write("device", Some(value.as_bytes()))?;
                value
            }
        };
        if !valid {
            for key in ["installation", "marker", "preferences"] {
                store.write(key, Some(id.as_bytes()))?;
            }
        }
        Ok(Self {
            device_id,
            id,
            credentials,
        })
    }

    /// 将会话绑定到当前安装，整个记录交给平台一次性写入。
    pub fn encode(&self, credentials: Vec<u8>) -> Vec<u8> {
        serde_json::to_vec(&Envelope {
            installation: self.id.clone(),
            credentials,
        })
        .expect("byte envelope")
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::HashMap;
    #[derive(Default)]
    struct Memory(Mutex<HashMap<String, Vec<u8>>>);
    impl Storage for Memory {
        fn read(&self, k: &str) -> Result<Option<Vec<u8>>, String> {
            Ok(self.0.lock().unwrap().get(k).cloned())
        }
        fn write(&self, k: &str, v: Option<&[u8]>) -> Result<(), String> {
            let mut map = self.0.lock().unwrap();
            match v {
                Some(bytes) => {
                    map.insert(k.into(), bytes.to_vec());
                }
                None => {
                    map.remove(k);
                }
            }
            Ok(())
        }
    }
    #[test]
    fn reinstall_keeps_device_and_rejects_credentials() {
        let store = Memory::default();
        let first = Installation::open(&store).unwrap();
        store
            .write("session", Some(&first.encode(vec![1])))
            .unwrap();
        assert_eq!(
            Installation::open(&store).unwrap().credentials,
            Some(vec![1])
        );
        for key in ["preferences", "marker", "installation"] {
            store.write(key, None).unwrap();
            let next = Installation::open(&store).unwrap();
            assert_ne!(first.id, next.id);
            assert_eq!(first.device_id, next.device_id);
            assert!(next.credentials.is_none());
            assert!(store.read("session").unwrap().is_none());
            store.write("session", Some(&next.encode(vec![2]))).unwrap();
        }
    }
}
