Place TLS certificate files for public web HTTPS here.

Required files:
- fullchain.pem
- privkey.pem

Without them Nginx does not start. See ../README.md for a self-signed test
certificate.

These files are mounted read-only into the container at:
/etc/nginx/certs

For NAS production, provide valid certificates from your CA or reverse proxy.
