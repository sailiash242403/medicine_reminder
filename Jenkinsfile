pipeline {
    agent any

    options {
        timestamps()
        disableConcurrentBuilds()
    }

    environment {
        IMAGE_NAME = 'thatavarthi403/medicine_reminder'
        NAMESPACE = 'medicine-reminder'
        DEPLOYMENT = 'medicine-reminder'
        CONTAINER_NAME = 'medicine-reminder'
        SMOKE_TEST_URL = 'http://host.docker.internal:30763/'
    }

    stages {
        stage('Checkout') {
            steps {
                git branch: 'main',
                    url: 'https://github.com/sailiash242403/medicine_reminder.git'
            }
        }

        stage('Go Dependencies') {
            steps {
                sh '''
                    go version
                    go mod download
                    go mod verify
                '''
            }
        }

        stage('Unit Tests and Coverage') {
            steps {
                sh '''
                    go test -v -coverprofile=coverage.out ./...
                    go tool cover -func=coverage.out
                '''
            }
        }

        stage('Go Vet') {
            steps {
                sh 'go vet ./...'
            }
        }

        stage('Trivy Filesystem Scan') {
            steps {
                sh '''
                    mkdir -p reports

                    trivy fs \
                      --scanners vuln,misconfig \
                      --exit-code 0 \
                      --format json \
                      --output reports/trivy-fs-report.json .

                    trivy fs \
                      --scanners secret \
                      --exit-code 0 \
                      --format table .
                '''
            }
        }

        stage('SonarQube Analysis') {
            steps {
                script {
                    def scannerHome = tool 'SonarScanner'

                    withSonarQubeEnv('SonarQube') {
                        sh "${scannerHome}/bin/sonar-scanner"
                    }
                }
            }
        }

        stage('Quality Gate') {
            steps {
                timeout(time: 5, unit: 'MINUTES') {
                    waitForQualityGate abortPipeline: true
                }
            }
        }

        stage('Docker Build') {
            steps {
                sh '''
                    docker build \
                      -t ${IMAGE_NAME}:${BUILD_NUMBER} \
                      -t ${IMAGE_NAME}:latest .
                '''
            }
        }

        stage('Trivy Docker Image Scan') {
            steps {
                sh '''
                    echo "Scanning Docker image..."

                    trivy image \
                      --scanners vuln \
                      --severity HIGH,CRITICAL \
                      --exit-code 1 \
                      --format json \
                      --output reports/trivy-image-report.json \
                      ${IMAGE_NAME}:${BUILD_NUMBER}
                '''
            }
        }

        stage('Docker Push') {
            steps {
                withCredentials([
                    usernamePassword(
                        credentialsId: 'dockerhub-creds',
                        usernameVariable: 'DOCKER_USER',
                        passwordVariable: 'DOCKER_TOKEN'
                    )
                ]) {
                    sh '''
                        set +x

                        echo "$DOCKER_TOKEN" | docker login \
                          -u "$DOCKER_USER" --password-stdin

                        docker push ${IMAGE_NAME}:${BUILD_NUMBER}
                        docker push ${IMAGE_NAME}:latest

                        docker logout
                    '''
                }
            }
        }

        stage('Deploy and Smoke Test') {
            steps {
                script {
                    withCredentials([
                        file(
                            credentialsId: 'kubeconfig',
                            variable: 'KUBECONFIG'
                        )
                    ]) {

                        // Capture currently deployed image
                        env.PREVIOUS_IMAGE = sh(
                            script: '''
                                kubectl get deployment ${DEPLOYMENT} \
                                  -n ${NAMESPACE} \
                                  -o jsonpath='{.spec.template.spec.containers[?(@.name=="medicine-reminder")].image}'
                            ''',
                            returnStdout: true
                        ).trim()

                        if (!env.PREVIOUS_IMAGE) {
                            error('Could not identify the previous deployment image. Aborting deployment.')
                        }

                        echo "Previous image: ${env.PREVIOUS_IMAGE}"

                        // Enable rollback only after capturing old image
                        env.DEPLOYMENT_ATTEMPTED = 'true'

                        sh '''
                            set -eu

                            echo "Applying deployment manifest..."

                            kubectl apply -f k8s/medicine-reminder.yaml

                            echo "Deploying image: ${IMAGE_NAME}:${BUILD_NUMBER}"

                            kubectl set image \
                              deployment/${DEPLOYMENT} \
                              ${CONTAINER_NAME}=${IMAGE_NAME}:${BUILD_NUMBER} \
                              -n ${NAMESPACE}

                            echo "Waiting for Kubernetes rollout..."

                            kubectl rollout status \
                              deployment/${DEPLOYMENT} \
                              -n ${NAMESPACE} \
                              --timeout=180s

                            echo "Starting HTTP smoke test..."

                            ATTEMPT=1
                            MAX_ATTEMPTS=12

                            while [ "$ATTEMPT" -le "$MAX_ATTEMPTS" ]; do

                                if curl -fsS \
                                  --max-time 10 \
                                  "${SMOKE_TEST_URL}" \
                                  -o /dev/null; then

                                    echo "Smoke test passed: HTTP endpoint responded successfully."
                                    exit 0
                                fi

                                echo "Smoke test attempt ${ATTEMPT} failed."

                                ATTEMPT=$((ATTEMPT + 1))
                                sleep 5
                            done

                            echo "Smoke test failed after all attempts."
                            exit 1
                        '''
                    }
                }
            }
        }
    }

    post {
        always {
            archiveArtifacts artifacts: 'reports/*.json',
                             allowEmptyArchive: true
        }

        success {
            echo 'Medicine Reminder CI/CD pipeline completed successfully!'
        }

        failure {
            echo 'Pipeline failed. Checking whether deployment rollback is required.'

            script {
                if (env.DEPLOYMENT_ATTEMPTED == 'true' &&
                    env.PREVIOUS_IMAGE?.trim()) {

                    withCredentials([
                        file(
                            credentialsId: 'kubeconfig',
                            variable: 'KUBECONFIG'
                        )
                    ]) {
                        echo "Restoring previous image: ${env.PREVIOUS_IMAGE}"

                        sh '''
                            set -eu

                            kubectl set image \
                              deployment/${DEPLOYMENT} \
                              ${CONTAINER_NAME}="${PREVIOUS_IMAGE}" \
                              -n ${NAMESPACE}

                            kubectl rollout status \
                              deployment/${DEPLOYMENT} \
                              -n ${NAMESPACE} \
                              --timeout=180s

                            echo "Rollback completed."

                            kubectl get deployment ${DEPLOYMENT} \
                              -n ${NAMESPACE}

                            kubectl get pods -n ${NAMESPACE}
                        '''
                    }
                } else {
                    echo 'No deployment rollback required.'
                }
            }
        }
    }
}
