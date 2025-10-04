.PHONY: build-app-image
# Build the app image on the remote server (norsemyth.nl)
build-app-image:
	@DOCKER_HOST=ssh://root@212.227.102.19 docker build -t blijf5-app:latest .
	@DOCKER_HOST=ssh://root@212.227.102.19 docker system prune -f

# SSH into server and build from /root/projects directory
build-app-image-remote:
	@echo "Building Docker image on remote server..."
	@ssh root@212.227.102.19 'cd /root/projects/surtur && docker build -t blijf5-app:latest .'
	@ssh root@212.227.102.19 'docker system prune -f'
	@echo "Remote build completed"


.PHONY: deploy
# Deploy the app to the remote server (norsemyth.nl)
deploy:
	@./scripts/deploy.sh