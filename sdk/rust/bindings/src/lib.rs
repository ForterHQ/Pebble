//! Platform bindings for the Rust Pebble SDK.

#[cfg(feature = "mobile")]
mod mobile;
#[cfg(feature = "mobile")]
pub use mobile::*;

#[cfg(feature = "mobile")]
uniffi::setup_scaffolding!();

#[cfg(feature = "harmony")]
mod harmony;

#[cfg(any(feature = "mobile", feature = "harmony"))]
mod service;
#[cfg(feature = "mobile")]
pub use service::mobile::*;
