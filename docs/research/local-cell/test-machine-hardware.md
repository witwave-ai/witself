# Hardware for the three owner test machines

Status: **buying specification, 2026-12-18. Nothing is ordered.** This page says
what each of the three physical test machines must be, so that a person or an
assistant can search retail listings against it. It records requirements only:
no listing, seller or order.

The local cell is installed, restarted, put to sleep, updated and removed on
real machines before a release is called supported on that platform. Shared CI
runners cannot do all of that: they cannot be rebooted, they do not sleep, and
none offers the oldest macOS release the product supports. Three machines that
the project owns cover the gap, one per platform.

## What all three share

- **Shape.** A compact laptop (13 to 14 inch screen) is preferred, because it
  brings its own screen and keyboard for first setup and for a recovery
  reinstall. A mini PC or small desktop that meets the same specification is
  equally acceptable. Size, weight, webcam, speakers and battery life do not
  matter: each machine sits on mains power on a shelf.
- **Condition.** Refurbished or used is expected. Cosmetic wear is irrelevant.
  The screen, keyboard, trackpad, storage, at least one USB port, the network
  connection and the charger must work, and the charger must be included.
- **Network.** A built-in wired Ethernet port is preferred. A USB-C or USB-A
  port that takes an Ethernet adapter is acceptable.
- **Seller.** A refurbisher or retailer with a stated return window of at least
  14 days (30 preferred) and a stated warranty. An anonymous marketplace seller
  with few ratings is a last resort.
- **Not locked to a previous owner.** No firmware or BIOS password, no
  anti-theft tracking still active, and no enrolment in a previous owner's
  device management. Each section says what that means for its platform. A
  listing that is silent on this is acceptable only with the return window
  above, because it is the first thing checked on arrival.
- **One search may serve two machines.** The Windows and Linux machines can be
  two units of the same model.

## Machine 1: Windows

Purpose: a clean Windows 11 installation that is erased and reinstalled from a
USB stick many times.

| | Requirement |
|---|---|
| Processor | Intel or AMD, 64-bit (x86-64), and on Microsoft's list of processors supported by Windows 11: Intel Core 8th generation or newer, AMD Ryzen 2000 series or newer, or a current Intel N-series. **Not ARM** (no Snapdragon). |
| Firmware | UEFI with Secure Boot and TPM 2.0. Any processor on the list above has them. |
| Memory | **16 GB installed.** "Upgradeable to 16 GB" does not count. |
| Storage | SSD of 256 GB or more; 512 GB preferred. Not eMMC. |
| Operating system | **Windows 11 Pro, licensed.** Windows 11 Home does not qualify, and neither does a machine sold in S mode only. The licence should be the kind held in the machine's firmware, so that a clean reinstall activates without a key; business model lines sold with Pro normally are. |
| Must boot | From a USB installer, with the boot menu reachable (no BIOS password). |
| Not locked | Not registered in a previous owner's Windows Autopilot or other device management: a registered machine demands that organisation's sign-in during setup. |
| Price | Target under $350. Limit $550. |

Model lines that usually fit: Lenovo ThinkPad T480, T490, T14, X280, X390;
Dell Latitude 7400, 7490, 5400, 7420; HP EliteBook 840 G5 to G8. Going rate on
2026-12-18 for a 14-inch unit of this kind with 16 GB and Windows 11 Pro:
about $270 to $340.

## Machine 2: Mac

Purpose: an Apple-silicon Mac that runs **macOS 14.0**, the oldest release the
product supports. It also hosts ARM Linux virtual machines and clean macOS 14.0
virtual machines, which is why it needs 16 GB.

A Mac cannot run a macOS release older than the one its model first shipped
with. That rule decides which models qualify.

| | Requirement |
|---|---|
| Chip | **Apple M1 or M2 family only** (M1, M1 Pro, M1 Max, M2, M2 Pro, M2 Max). Every Mac with these chips first shipped before macOS 14.0. |
| Qualifying models | MacBook Air 13-inch M1 (2020) or M2 (2022); MacBook Air 15-inch M2 (2023); MacBook Pro 13-inch M1 (2020) or M2 (2022); MacBook Pro 14-inch M1 Pro (2021) or M2 Pro (2023); Mac mini M1 (2020) or M2 (2023); iMac 24-inch M1 (2021). |
| **Do not buy** | Any M3, M4 or later Mac, any MacBook Neo, and any Intel Mac. An M3 or later Mac first shipped with a release newer than 14.0 and cannot go back to it. Intel Macs are a separate, undecided question. |
| Memory | **16 GB.** Most units on sale have 8 GB; read the memory figure of the exact configuration, not the model's headline. |
| Storage | 256 GB or more. |
| Not locked | Activation Lock off (removed from the previous owner's Apple account and Find My), **and** not enrolled in device management (no "Remote Management" screen during setup; not in an organisation's Apple Business Manager). No firmware password. |
| Installed macOS | Any. It will be erased and set to 14.0. A unit listed as still on macOS 26 or earlier is preferred if the listing says. |
| Battery | Any health that is not flagged for service. |
| Price | Target under $550. Limit $650. |

Going rate on 2026-12-18 for a MacBook Air 13-inch M1 with 16 GB and 256 GB:
about $470 to $600 by cosmetic grade. The 8 GB version is about $100 to $150
cheaper and does not qualify. A laptop or an iMac is preferred over a Mac mini
for one reason beyond setup: whether a Mac with no display attached sleeps
normally is not yet proven here.

## Machine 3: Linux

Purpose: a Linux host that runs several x86-64 Linux virtual machines under
KVM, one distribution at a time, including one that does not use systemd.

| | Requirement |
|---|---|
| Processor | Intel Core i5 or i7, 8th generation or newer, or AMD Ryzen 5 or 7. **Four cores or more.** 64-bit x86 only: not ARM, not a Chromebook, not a dual-core Celeron or Pentium. |
| Virtualisation | Intel VT-x or AMD-V, which every processor above has. It is switched on in the BIOS, so the BIOS must not be password-locked. |
| Memory | **16 GB installed.** A free memory slot, or support for 32 GB, is a plus. |
| Storage | SSD of 256 GB or more; 512 GB preferred, because each virtual machine has its own disk. |
| Operating system | Irrelevant. It is erased. A unit sold with no operating system is fine. |
| Linux support | A model line with a long record under Linux is strongly preferred: Lenovo ThinkPad T480, T490, T14, X1 Carbon (6th generation or newer), X280, X390; Dell Latitude 7490, 7400, 5400, 5490; HP EliteBook 840 G5 to G7. |
| Price | Target under $250. Limit $350. |

Going rate on 2026-12-18 for a 14-inch ThinkPad T480 or T490 with 16 GB:
about $230 to $300.

## What to read on a listing before choosing it

1. The price of the **exact configuration** with 16 GB, not a "from" price that
   belongs to a smaller one.
2. Memory and storage as installed.
3. For Windows: the edition, in words. "Windows 11 Pro", not "Windows 11".
4. For the Mac: the chip, and the model year.
5. Cosmetic grade, and whether the charger is included.
6. The return window in days, who pays return shipping, and the warranty.
7. Who the seller is: the retailer itself, a named refurbisher, or a third
   party on a marketplace.
8. Anything the listing says about locks, passwords or device management.

## What is checked on arrival, inside the return window

- It powers on, and the firmware or BIOS setup opens without a password.
- It erases and reinstalls from a USB stick.
- Windows: setup completes with a local account and no organisation sign-in,
  and Windows reports itself activated as Pro.
- Mac: setup completes with no Activation Lock and no Remote Management
  screen, and macOS 14.0 installs.
- Linux: the installer boots, and virtualisation can be enabled.

A machine that fails any of these goes back.
