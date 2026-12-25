# The application of the M1 end to end test. It serves one page on $PORT.
FROM busybox:1.37
RUN echo e2e-build-marker && mkdir /www && echo "hello from version 1" >/www/index.html
CMD ["sh", "-c", "echo application listening on $PORT && exec httpd -f -v -p \"$PORT\" -h /www"]
