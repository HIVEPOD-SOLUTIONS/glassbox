//! The one check every Glassbox contract's `migrate` entry point runs before it touches state.
//!
//! A contract records its own name and version with cw2 when it is instantiated. A migration is
//! allowed only when the stored name is this contract's name (so the anchor's code cannot be
//! migrated over the treasury's state, or the reverse) and the version being migrated to is not
//! lower than the stored one (no downgrades). The same version is allowed, so a repeated migrate
//! is harmless. Anything that does not parse as `major.minor.patch` is refused, never guessed at.

#![deny(clippy::float_arithmetic)]

use cosmwasm_std::{StdError, StdResult, Storage};

#[derive(thiserror::Error, Debug, PartialEq)]
pub enum MigrateError {
    #[error("{0}")]
    Std(#[from] StdError),
    #[error("cannot migrate: no contract version is stored (instantiated before cw2 versioning)")]
    NoVersion,
    #[error("cannot migrate: the stored contract is {stored:?}, this code is {expected:?}")]
    WrongContract { stored: String, expected: String },
    #[error(
        "cannot migrate: version {stored} is newer than this code's {new} (downgrades are refused)"
    )]
    Downgrade { stored: String, new: String },
    #[error("cannot migrate: version {0:?} is not major.minor.patch")]
    BadVersion(String),
}

/// `major.minor.patch`, digits only. Pre-release and build suffixes are rejected on purpose.
pub fn parse_version(s: &str) -> Option<(u64, u64, u64)> {
    let mut it = s.split('.');
    let mut next = || {
        let p = it.next()?;
        if p.is_empty() || !p.bytes().all(|b| b.is_ascii_digit()) {
            return None;
        }
        p.parse::<u64>().ok()
    };
    let v = (next()?, next()?, next()?);
    if it.next().is_some() {
        return None;
    }
    Some(v)
}

/// Records `name` and `version` (call from `instantiate`).
pub fn set_version(storage: &mut dyn Storage, name: &str, version: &str) -> StdResult<()> {
    cw2::set_contract_version(storage, name, version)
}

/// Checks that migrating the stored contract to `name` at `version` is allowed and, if so,
/// records the new version.
pub fn check_migration(
    storage: &mut dyn Storage,
    name: &str,
    version: &str,
) -> Result<(), MigrateError> {
    let stored = cw2::get_contract_version(storage).map_err(|_| MigrateError::NoVersion)?;
    if stored.contract != name {
        return Err(MigrateError::WrongContract {
            stored: stored.contract,
            expected: name.to_string(),
        });
    }
    let new = parse_version(version).ok_or_else(|| MigrateError::BadVersion(version.into()))?;
    let old = parse_version(&stored.version)
        .ok_or_else(|| MigrateError::BadVersion(stored.version.clone()))?;
    if old > new {
        return Err(MigrateError::Downgrade {
            stored: stored.version,
            new: version.into(),
        });
    }
    set_version(storage, name, version)?;
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use cosmwasm_std::testing::MockStorage;

    #[test]
    fn parses_only_plain_triples() {
        assert_eq!(parse_version("0.1.0"), Some((0, 1, 0)));
        assert_eq!(parse_version("10.20.30"), Some((10, 20, 30)));
        for bad in [
            "",
            "1",
            "1.2",
            "1.2.3.4",
            "1.2.x",
            "1.2.3-rc1",
            "1.2.3+b",
            "v1.2.3",
            "1..3",
            "-1.2.3",
            " 1.2.3",
            "1.2.3 ",
            "99999999999999999999.0.0",
        ] {
            assert_eq!(parse_version(bad), None, "{bad:?}");
        }
    }

    #[test]
    fn migration_rules() {
        let mut s = MockStorage::new();
        assert_eq!(
            check_migration(&mut s, "a", "1.0.0"),
            Err(MigrateError::NoVersion)
        );
        set_version(&mut s, "a", "1.2.3").unwrap();
        // same version, patch/minor/major upgrades are allowed and recorded
        check_migration(&mut s, "a", "1.2.3").unwrap();
        check_migration(&mut s, "a", "1.2.4").unwrap();
        assert_eq!(cw2::get_contract_version(&s).unwrap().version, "1.2.4");
        check_migration(&mut s, "a", "1.10.0").unwrap(); // numeric, not lexical, comparison
        check_migration(&mut s, "a", "2.0.0").unwrap();
        // downgrades are refused and the stored version stays
        for v in ["1.99.99", "2.0.0-rc1"] {
            assert!(check_migration(&mut s, "a", v).is_err(), "{v}");
        }
        assert_eq!(
            check_migration(&mut s, "a", "1.0.0"),
            Err(MigrateError::Downgrade {
                stored: "2.0.0".into(),
                new: "1.0.0".into()
            })
        );
        assert_eq!(cw2::get_contract_version(&s).unwrap().version, "2.0.0");
        // a different contract name is refused
        assert_eq!(
            check_migration(&mut s, "b", "9.0.0"),
            Err(MigrateError::WrongContract {
                stored: "a".into(),
                expected: "b".into()
            })
        );
        // a stored version that does not parse is refused
        set_version(&mut s, "a", "weird").unwrap();
        assert_eq!(
            check_migration(&mut s, "a", "1.0.0"),
            Err(MigrateError::BadVersion("weird".into()))
        );
    }
}
