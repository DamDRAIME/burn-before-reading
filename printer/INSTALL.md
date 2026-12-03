# Onboarding a new *Burner* / printer

## Define your printer

Run the command and look for the *Vendor ID* and *Product ID*:
```sh
lsusb
```

Find your printer, for instance:
```
    Bus 001 Device 001: ID 1d6b:0002 Linux Foundation 2.0 root hub
--> Bus 001 Device 002: ID 0fe6:811e ICS Advent Parallel Adapter    <--
    Bus 002 Device 001: ID 1d6b:0003 Linux Foundation 3.0 root hub
    ...
```

Write down the IDs `xxxx:xxxx`, then issue the following command so you can get the “Interface” number and “End Point”:

```sh
lsusb -vvv -d xxxx:xxxx | grep iInterface
lsusb -vvv -d xxxx:xxxx | grep bEndpointAddress | grep OUT
```
The first command will yield the *Interface* number that must be handy to have and the second yields the *Output Endpoint* address.

By default the *Interface* number is `0` and the *Output Endpoint* address is `0x01`. If you have other values then you can define them on your instance.

If you have a generic *Interface* and *Output Endpoint*, then you can instantiate your USB printer becomes as simple as (following the example of above):

```python
p = printer.Usb(0x0fe6, 0x811e)
```

Otherwise, assuming that we have another printer, with the following attributes:
- *Vendor ID*: `2730`
- *Product ID*: `0fff`
- *Interface*: `0`
- *Input Endpoint*: `0x81`
- *Output Endpoint*: `0x02`

then the USB printer should be instantiate with:
```python
p = printer.Usb(0x2730, 0x0fff, 0, 0x81, 0x02)
```

## Troubleshooting
> By default, Linux blocks non-root users from talking directly to raw USB devices.

If you get the error `Device not found (Unable to open USB printer on(...))` when using `python-escpos`, it means that the lib can't access the USB device. This happens due to missing permissions on Linux. To solve this follow those steps:

1. Create a udev rule to grant your user group access to the printer

```sh
echo 'SUBSYSTEM=="usb", ATTRS{idVendor}=="0fe6", ATTRS{idProduct}=="811e", MODE="0664", GROUP="dialout"' | sudo tee /etc/udev/rules.d/99-escpos.rules
```

2. Add your user to the `dialout` group

```sh
sudo usermod -a -G dialout $USER
```

3. Reload the rules and re-plug the printer

```sh
sudo udevadm control --reload-rules && sudo udevadm trigger
```