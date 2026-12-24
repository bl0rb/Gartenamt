FROM nginx:1.31-alpine@sha256:25a0ee122bb000ec1286aa01f6dd34c8e01fb1a2c730e723398c513093cdc2c8

# HTTPS-Port aus Sicht der Besucher. Das nginx-Image setzt ihn beim Start in die
# Vorlage ein; der Filter lässt nginx-eigene Variablen wie $host unberührt.
ENV PUBLIC_HTTPS_PORT=443
ENV NGINX_ENVSUBST_FILTER=^PUBLIC_HTTPS_PORT

COPY nginx.conf /etc/nginx/templates/default.conf.template
COPY site/ /usr/share/nginx/html/

EXPOSE 80
EXPOSE 443
