//! 共享运行时、安装状态及设备身份。
pub mod installation;
use std::sync::OnceLock;
pub use tokio_util::sync::CancellationToken;
#[doc(hidden)]
pub fn runtime() -> &'static tokio::runtime::Runtime {
    static RUNTIME: OnceLock<tokio::runtime::Runtime> = OnceLock::new();
    RUNTIME.get_or_init(|| {
        tokio::runtime::Builder::new_multi_thread()
            .worker_threads(2)
            .thread_name("pebble-sdk")
            .enable_all()
            .build()
            .expect("start Pebble SDK worker runtime")
    })
}
