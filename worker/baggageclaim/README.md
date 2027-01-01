# Baggageclaim

*A volume manager for Concourse containers*

![Baggage Claim](https://farm4.staticflickr.com/3365/4623535134_c88f474f8d_d.jpg)

[by](https://creativecommons.org/licenses/by-nc-nd/2.0/) [atmx](https://www.flickr.com/photos/atmtx/)

## About

The Concourse worker runs *Baggageclaim* as an embedded service and provides
the certificates for mutual TLS (mTLS). Baggageclaim lets clients create and
layer volumes on the worker for use as [bind mounts][bind-mounts] or container
root filesystems. Multiple containers can share a base volume while keeping
their changes in separate copy-on-write (CoW) layers.

[bind-mounts]: http://man7.org/linux/man-pages/man8/mount.8.html#COMMAND-LINE_OPTIONS
